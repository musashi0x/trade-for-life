'use client';

import { useEffect, useRef } from 'react';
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
import { barsFromCandles, mergeFrame, type Bar } from '@/lib/trade/candleSeries';
import { isPositive, parseFixed, toNumber } from '@/lib/trade/fixed';
import type { MarketStore } from '@/lib/trade/marketStore';
import { stepDecimals } from '@/lib/trade/orderMath';

interface Palette {
  text: string;
  grid: string;
  border: string;
  bid: string;
  ask: string;
  bidVolume: string;
  askVolume: string;
  crosshair: string;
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
    crosshair: v('--color-border-focus'),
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
 * `kline` slice, applied straight to the chart through a store subscription rather than React
 * state, so a frame per trade does not re-render anything. Frames are merged only onto the
 * history they belong to: while a new symbol's or interval's history is loading the chart keeps
 * the old bars (dimmed by the panel) and ignores frames, and the latest frame is applied as soon
 * as the matching history lands.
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
  const onGapRef = useRef(onGap);
  useEffect(() => {
    onGapRef.current = onGap;
  });

  // Create once, at the container's measured size. Sized explicitly rather than with
  // `autoSize`, whose first measurement lands a frame later: data set onto a zero-width chart
  // gets squeezed to the minimum bar spacing and stays that way after the resize.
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
      timeScale: { borderColor: palette.border, timeVisible: true, secondsVisible: false, rightOffset: 4 },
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
    const resize = new ResizeObserver(() => chart.resize(el.clientWidth, el.clientHeight));
    resize.observe(el);
    return () => {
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

  // History for this symbol and interval, plus the latest forming frame if the stream has one.
  useEffect(() => {
    const h = handlesRef.current;
    if (!h || !historyReady) return;
    const key = `${symbol}:${interval}`;
    const expected = { symbol, interval };
    let bars = barsFromCandles(candles);
    const frame = store.getSnapshot().kline;
    if (frame) bars = mergeFrame(bars, frame, expected).bars;

    const previousKey = barsRef.current?.key;
    barsRef.current = { key, bars };
    h.candles.setData(bars.map(candlePoint));
    h.volume.setData(bars.map((b) => volumePoint(b, h.palette)));
    // A new pair or interval starts at the default zoom, latest bar at the right edge. (A
    // logical range set here could be computed against a not-yet-measured, zero-width canvas.)
    if (previousKey !== key) h.chart.timeScale().resetTimeScale();
  }, [symbol, interval, candles, historyReady, store]);

  // Forming candle: straight from the store to the chart.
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
