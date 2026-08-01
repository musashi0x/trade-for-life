import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { ScanEngine } from './scanEngine';
import { BinanceClient } from '@/lib/binance/client';
import { KlineCache } from '@/lib/binance/klineCache';
import { WeightedRequestQueue } from '@/lib/binance/rateLimiter';
import { evaluateAlerts } from '@/lib/alerts/alertEngine';
import { DEFAULT_SETTINGS } from '@/lib/constants';
import { downThenUp, makeCandles, monotonicUp } from '@/lib/indicators/fixtures';
import type { Candle, ScanResult, ScannerSettings, SymbolInfo } from '@/types';

const HOUR = 3_600_000;

const settings: ScannerSettings = {
  ...DEFAULT_SETTINGS,
  emaFastPeriod: 8,
  emaSlowPeriod: 21,
  enabledTimeframes: ['1h'],
};

/** Re-anchors a fixture series so its newest candle closes just before `endCloseTime`. */
function anchored(closes: number[], endCloseTime: number): Candle[] {
  const candles = makeCandles(closes, HOUR);
  const shift = endCloseTime - candles[candles.length - 1]!.closeTime;
  return candles.map((c) => ({
    ...c,
    openTime: c.openTime + shift,
    closeTime: c.closeTime + shift,
  }));
}

function symbolInfo(symbol: string, volume = 1_000_000): SymbolInfo {
  return {
    symbol,
    baseAsset: symbol.replace('USDT', ''),
    quoteAsset: 'USDT',
    quoteVolume24h: volume,
    lastPrice: 100,
    priceChangePercent24h: 1,
  };
}

/**
 * A client stub that answers from canned series. `calls` records what was actually
 * fetched, which is how the cache-reuse assertions are made.
 */
function stubClient(series: Record<string, number[]>, universe: SymbolInfo[]) {
  const calls: string[] = [];

  const client = {
    queue: new WeightedRequestQueue(10_000, 8),
    fetchUniverse: vi.fn(async () => universe),
    fetchKlines: vi.fn(async (symbol: string) => {
      calls.push(symbol);
      const closes = series[symbol];
      if (!closes) throw new Error(`no series for ${symbol}`);
      return anchored(closes, Date.now() - 1);
    }),
  } as unknown as BinanceClient;

  return { client, calls };
}

describe('ScanEngine sweep', () => {
  beforeEach(() => vi.useFakeTimers());
  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it('lists only symbols forming a trend and drops the rest', async () => {
    const universe = [symbolInfo('FORMUSDT'), symbolInfo('FLATUSDT')];
    const { client } = stubClient(
      { FORMUSDT: downThenUp(100, 8), FLATUSDT: monotonicUp(150) },
      universe,
    );

    const completed: ScanResult[][] = [];
    const engine = new ScanEngine({
      client,
      cache: new KlineCache(),
      callbacks: {
        onResult: () => {},
        onProgress: () => {},
        onCycleComplete: (list) => completed.push(list),
      },
    });

    engine.start(settings);
    await vi.advanceTimersByTimeAsync(100);

    expect(completed).toHaveLength(1);
    expect(completed[0]!.map((r) => r.symbol)).toEqual(['FORMUSDT']);
    expect(completed[0]![0]!.formingTimeframes).toEqual(['1h']);
    engine.stop();
  });

  it('counts a failing symbol without aborting the sweep', async () => {
    const universe = [symbolInfo('BADUSDT'), symbolInfo('FORMUSDT')];
    const { client } = stubClient({ FORMUSDT: downThenUp(100, 8) }, universe);

    const errors: string[] = [];
    const completed: ScanResult[][] = [];
    const engine = new ScanEngine({
      client,
      cache: new KlineCache(),
      callbacks: {
        onResult: () => {},
        onProgress: () => {},
        onCycleComplete: (list) => completed.push(list),
        onError: (m) => errors.push(m),
      },
    });

    engine.start(settings);
    await vi.advanceTimersByTimeAsync(100);

    expect(errors[0]).toContain('BADUSDT');
    expect(completed[0]!.map((r) => r.symbol)).toEqual(['FORMUSDT']);
    expect(engine.getProgress().errored).toBe(1);
    engine.stop();
  });

  it('reuses the cached series while the candle is still open', async () => {
    const universe = [symbolInfo('FORMUSDT')];
    const { client, calls } = stubClient({ FORMUSDT: downThenUp(100, 8) }, universe);

    const engine = new ScanEngine({
      client,
      cache: new KlineCache(),
      callbacks: { onResult: () => {}, onProgress: () => {}, onCycleComplete: () => {} },
    });

    engine.start(settings);
    await vi.advanceTimersByTimeAsync(100);
    expect(calls).toHaveLength(1);

    // The next interval tick lands inside the same 1h candle: no refetch.
    await vi.advanceTimersByTimeAsync(60_000);
    expect(calls).toHaveLength(1);

    // An hour later the candle has closed, so the series is refetched.
    await vi.advanceTimersByTimeAsync(HOUR);
    expect(calls.length).toBeGreaterThan(1);
    engine.stop();
  });

  it('skips a tick while a cycle is still running', async () => {
    const universe = [symbolInfo('FORMUSDT')];
    const { client } = stubClient({ FORMUSDT: downThenUp(100, 8) }, universe);

    let release: (() => void) | undefined;
    (client.fetchKlines as unknown as ReturnType<typeof vi.fn>).mockImplementation(async () => {
      await new Promise<void>((resolve) => {
        release = resolve;
      });
      return anchored(downThenUp(100, 8), Date.now() - 1);
    });

    let cycles = 0;
    const engine = new ScanEngine({
      client,
      cache: new KlineCache(),
      callbacks: {
        onResult: () => {},
        onProgress: () => {},
        onCycleComplete: () => {
          cycles += 1;
        },
      },
    });

    engine.start(settings);
    await vi.advanceTimersByTimeAsync(180_000); // three ticks elapse while stuck
    expect(cycles).toBe(0);

    release?.();
    await vi.advanceTimersByTimeAsync(100);
    expect(cycles).toBe(1);
    engine.stop();
  });

  it('stops issuing requests once paused', async () => {
    const universe = Array.from({ length: 20 }, (_, i) => symbolInfo(`S${i}USDT`));
    const series = Object.fromEntries(universe.map((s) => [s.symbol, monotonicUp(150)]));
    const { client, calls } = stubClient(series, universe);

    const engine = new ScanEngine({
      client,
      cache: new KlineCache(),
      callbacks: { onResult: () => {}, onProgress: () => {}, onCycleComplete: () => {} },
    });

    engine.start(settings);
    engine.pause();
    await vi.advanceTimersByTimeAsync(120_000);

    const afterPause = calls.length;
    await vi.advanceTimersByTimeAsync(120_000);
    expect(calls.length).toBe(afterPause);
    expect(client.queue.isPaused()).toBe(true);
    engine.stop();
  });
});

describe('ScanEngine candle-close path', () => {
  beforeEach(() => vi.useFakeTimers());
  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  /**
   * The end-to-end alert wiring: a closed candle arrives, the engine reclassifies that
   * symbol/timeframe, and the previous/current pair it returns is what the alert engine
   * diffs. This is the path the WebSocket layer drives in the browser.
   */
  it('reclassifies on candle close and yields a diff that raises a formation alert', async () => {
    const universe = [symbolInfo('MOVEUSDT')];
    // A long decline: no forming state yet, so the first sweep leaves it off the list.
    const declining = Array.from({ length: 150 }, (_, i) => 200 - i);
    const { client } = stubClient({ MOVEUSDT: declining }, universe);

    const engine = new ScanEngine({
      client,
      cache: new KlineCache(),
      callbacks: { onResult: () => {}, onProgress: () => {}, onCycleComplete: () => {} },
    });

    engine.start(settings);
    await vi.advanceTimersByTimeAsync(100);
    expect(engine.getResults()).toHaveLength(0);

    // Now push closed candles that rally hard enough to cross the EMAs upward.
    let last: ReturnType<ScanEngine['applyClosedCandle']> = {};
    let openTime = Date.now();
    let price = declining[declining.length - 1]!;

    for (let i = 0; i < 12; i++) {
      price += 8;
      openTime += HOUR;
      last = engine.applyClosedCandle('MOVEUSDT', '1h', {
        openTime,
        open: price - 8,
        high: price,
        low: price - 8,
        close: price,
        volume: 1,
        closeTime: openTime + HOUR - 1,
      });
      if (last.current?.state === 'FORMING_UP') break;
    }

    expect(last.current?.state).toBe('FORMING_UP');

    const alerts = evaluateAlerts({
      symbol: 'MOVEUSDT',
      timeframe: '1h',
      previous: last.previous,
      current: last.current!,
      isWatched: true,
      settings,
    });

    expect(alerts.some((a) => a.type === 'TREND_FORMATION' && a.direction === 'UP')).toBe(true);
    expect(engine.getResults().map((r) => r.symbol)).toEqual(['MOVEUSDT']);
    engine.stop();
  });

  it('ignores a candle for a symbol with nothing cached', () => {
    const { client } = stubClient({}, []);
    const engine = new ScanEngine({
      client,
      cache: new KlineCache(),
      callbacks: { onResult: () => {}, onProgress: () => {}, onCycleComplete: () => {} },
    });

    engine.start(settings);
    const outcome = engine.applyClosedCandle('UNKNOWNUSDT', '1h', {
      openTime: 1,
      open: 1,
      high: 1,
      low: 1,
      close: 1,
      volume: 1,
      closeTime: 2,
    });

    expect(outcome).toEqual({});
    engine.stop();
  });
});
