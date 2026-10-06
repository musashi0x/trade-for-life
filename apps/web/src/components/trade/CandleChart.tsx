'use client';

import { useEffect, useRef, useState } from 'react';
import {
  CandlestickSeries,
  ColorType,
  CrosshairMode,
  HistogramSeries,
  createChart,
  type IChartApi,
  type ISeriesApi,
  type UTCTimestamp,
} from 'lightweight-charts';
import type { Candle, Timeframe } from '@trade-for-life/contracts';
import { useTheme } from '@/hooks/useTheme';
import {
  DEFAULT_RIGHT_OFFSET_BARS,
  composeSeries,
  defaultVisibleRange,
  mergeFrame,
  type Bar,
} from '@/lib/trade/candleSeries';
import { isPositive, parseFixed, toNumber } from '@/lib/trade/fixed';
import type { MarketStore } from '@/lib/trade/marketStore';
import { stepDecimals } from '@/lib/trade/orderMath';

/**
 * Where the workspace switches to its three-column desk (Tailwind's `lg`). Below it the page
 * scrolls vertically, so the chart leaves the mouse wheel to the page.
 */
const WIDE_QUERY = '(min-width: 64rem)';

interface Palette {
  text: string;
  grid: string;
  border: string;
  bid: string;
  ask: string;
  bidVolume: string;
  askVolume: string;
}

/**
 * The chart draws on a canvas, where CSS variables do not resolve, so the theme tokens are read
 * from the document and handed over as literal colours, and read again when the theme flips.
 */
function readPalette(): Palette {
  const css = getComputedStyle(document.documentElement);
  const v = (name: string) => css.getPropertyValue(name).trim();
  return {
    text: v('--color-text-muted'),
    grid: v('--color-chart-grid'),
    border: v('--color-desk-border'),
    bid: v('--color-bid'),
    ask: v('--color-ask'),
    bidVolume: v('--color-bid-volume'),
    askVolume: v('--color-ask-volume'),
  };
}

interface ChartHandles {
  chart: IChartApi;
  candles: ISeriesApi<'Candlestick'>;
  volume: ISeriesApi<'Histogram'>;
  palette: Palette;
}

function volumePoint(bar: Bar, palette: Palette) {
  return {
    time: bar.time as UTCTimestamp,
    value: bar.volume,
    color: bar.close >= bar.open ? palette.bidVolume : palette.askVolume,
  };
}

function candlePoint(bar: Bar) {
  return {
    time: bar.time as UTCTimestamp,
    open: bar.open,
    high: bar.high,
    low: bar.low,
    close: bar.close,
  };
}

/**
 * Candlesticks with a volume histogram (lightweight-charts, loaded client-only).
 *
 * Closed history comes in as `candles`; the forming candle comes from the stream store's
 * `kline` slice. Whenever history lands (a new pair or interval, or a reload) the whole series
 * is rebuilt with `composeSeries` (history plus the latest frame, in time order, whichever
 * arrived first) and the view is reset to the last ~120 bars with the live candle at the right
 * edge. That view is set explicitly rather than left to the library's own scroll keeping, which
 * can strand the view on old bars when a series grows while scrolled. After that, each new frame
 * goes straight from the store to the chart (`update`), without a React render.
 *
 * Sizing is ours, not `autoSize`: the chart is resized from a ResizeObserver, and a zero size
 * (a collapsed panel, a hidden tab) is ignored, since a zero-width time scale loses its zoom and
 * scroll. Nothing is drawn until the container has a real size.
 *
 * Stale history (the forming candle more than one interval past the last closed one, as on a
 * cold backend cache) is reported through `onGap`, so the panel can fetch it again.
 *
 * The library's TradingView attribution logo stays on: its NOTICE requires visible attribution.
 */
export default function CandleChart({
  symbol,
  interval,
  candles,
  historyReady,
  store,
  tickSize,
  onGap,
}: {
  symbol: string;
  interval: Timeframe;
  candles: readonly Candle[];
  /** True once `candles` answer for this symbol and interval (or failed for them). */
  historyReady: boolean;
  store: MarketStore;
  tickSize: string | null;
  onGap: () => void;
}) {
  const { resolved: theme } = useTheme();
  const containerRef = useRef<HTMLDivElement>(null);
  const handlesRef = useRef<ChartHandles | null>(null);
  const barsRef = useRef<{ key: string; bars: Bar[] } | null>(null);
  const [sized, setSized] = useState(false);
  const onGapRef = useRef(onGap);
  useEffect(() => {
    onGapRef.current = onGap;
  });

  // Create once. The ResizeObserver reports the first real size (and every later one); data
  // waits for `sized`.
  useEffect(() => {
    const el = containerRef.current;
    if (!el) return;
    const palette = readPalette();
    const chart = createChart(el, {
      width: el.clientWidth,
      height: el.clientHeight,
      layout: {
        background: { type: ColorType.Solid, color: 'transparent' },
        textColor: palette.text,
        fontSize: 11,
      },
      grid: {
        vertLines: { color: palette.grid },
        horzLines: { color: palette.grid },
      },
      rightPriceScale: { borderColor: palette.border },
      timeScale: {
        borderColor: palette.border,
        timeVisible: true,
        secondsVisible: false,
        rightOffset: DEFAULT_RIGHT_OFFSET_BARS,
      },
      crosshair: { mode: CrosshairMode.Normal },
    });
    const candleSeries = chart.addSeries(CandlestickSeries, {
      upColor: palette.bid,
      downColor: palette.ask,
      wickUpColor: palette.bid,
      wickDownColor: palette.ask,
      borderVisible: false,
    });
    candleSeries.priceScale().applyOptions({ scaleMargins: { top: 0.08, bottom: 0.24 } });
    const volumeSeries = chart.addSeries(HistogramSeries, {
      priceFormat: { type: 'volume' },
      priceScaleId: '',
      lastValueVisible: false,
      priceLineVisible: false,
    });
    volumeSeries.priceScale().applyOptions({ scaleMargins: { top: 0.8, bottom: 0 } });
    handlesRef.current = { chart, candles: candleSeries, volume: volumeSeries, palette };

    const resize = new ResizeObserver(() => {
      const width = el.clientWidth;
      const height = el.clientHeight;
      if (width <= 0 || height <= 0) return;
      chart.resize(width, height);
      setSized(true);
    });
    resize.observe(el);

    // Wheel zoom on the desk; below it the wheel scrolls the page, not the chart.
    const wide = window.matchMedia(WIDE_QUERY);
    const applyWheel = () =>
      chart.applyOptions({
        handleScroll: { mouseWheel: wide.matches },
        handleScale: { mouseWheel: wide.matches },
      });
    applyWheel();
    wide.addEventListener('change', applyWheel);

    return () => {
      wide.removeEventListener('change', applyWheel);
      resize.disconnect();
      handlesRef.current = null;
      barsRef.current = null;
      chart.remove();
    };
  }, []);

  // Theme flips: re-read the tokens and recolour everything, volume bars included.
  useEffect(() => {
    const h = handlesRef.current;
    if (!h) return;
    const palette = readPalette();
    h.palette = palette;
    h.chart.applyOptions({
      layout: { textColor: palette.text },
      grid: { vertLines: { color: palette.grid }, horzLines: { color: palette.grid } },
      rightPriceScale: { borderColor: palette.border },
      timeScale: { borderColor: palette.border },
    });
    h.candles.applyOptions({
      upColor: palette.bid,
      downColor: palette.ask,
      wickUpColor: palette.bid,
      wickDownColor: palette.ask,
    });
    const bars = barsRef.current?.bars;
    if (bars) h.volume.setData(bars.map((b) => volumePoint(b, palette)));
  }, [theme]);

  // Price axis precision follows the symbol's tick.
  useEffect(() => {
    const h = handlesRef.current;
    const tick = parseFixed(tickSize);
    if (!h || !tick || !isPositive(tick)) return;
    h.candles.applyOptions({
      priceFormat: { type: 'price', precision: stepDecimals(tickSize), minMove: toNumber(tick) },
    });
  }, [tickSize]);

  // History landed (or was reloaded): rebuild the whole series and reset the view.
  useEffect(() => {
    const h = handlesRef.current;
    if (!h || !historyReady || !sized) return;
    const expected = { symbol, interval };
    const { bars, gap } = composeSeries(candles, store.getSnapshot().kline, expected);

    barsRef.current = { key: `${symbol}:${interval}`, bars };
    h.candles.setData(bars.map(candlePoint));
    h.volume.setData(bars.map((b) => volumePoint(b, h.palette)));
    const range = defaultVisibleRange(bars.length);
    if (range) h.chart.timeScale().setVisibleLogicalRange(range);
    if (gap) onGapRef.current();
  }, [symbol, interval, candles, historyReady, sized, store]);

  // Forming candle: straight from the store to the chart, onto the history it belongs to.
  useEffect(() => {
    const key = `${symbol}:${interval}`;
    const expected = { symbol, interval };
    let lastFrame = store.getSnapshot().kline;
    return store.subscribe(() => {
      const frame = store.getSnapshot().kline;
      if (frame === lastFrame || !frame) return;
      lastFrame = frame;
      const h = handlesRef.current;
      const held = barsRef.current;
      if (!h || !held || held.key !== key) return;
      const { bars, merge } = mergeFrame(held.bars, frame, expected);
      if (merge.action === 'ignore') return;
      held.bars = bars;
      h.candles.update(candlePoint(merge.bar));
      h.volume.update(volumePoint(merge.bar, h.palette));
      if (merge.gap) onGapRef.current();
    });
  }, [store, symbol, interval]);

  return <div ref={containerRef} className="absolute inset-0" />;
}
