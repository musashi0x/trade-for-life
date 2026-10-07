import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { ScanEngine, type MarketDataSource, type SymbolUpdate } from './scanEngine';
import { KlineCache } from '@/lib/binance/klineCache';
import { RequestGate } from '@/lib/api/marketData';
import { evaluateAlerts } from '@/lib/alerts/alertEngine';
import { DEFAULT_SETTINGS } from '@/lib/constants';
import {
  makeCandles,
  monotonicDown,
  monotonicUp,
  ribbonFlipUp,
} from '@/lib/indicators/fixtures';
import { TIMEFRAMES } from '@/lib/timeframes';
import type { Candle, ScanResult, ScannerSettings, SymbolInfo, Timeframe } from '@/types';

const HOUR = 3_600_000;

const settings: ScannerSettings = {
  ...DEFAULT_SETTINGS,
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

  const client: MarketDataSource = {
    queue: new RequestGate(),
    fetchUniverse: vi.fn(async () => universe),
    fetchKlines: vi.fn(async (symbol: string) => {
      calls.push(symbol);
      const closes = series[symbol];
      if (!closes) throw new Error(`no series for ${symbol}`);
      return anchored(closes, Date.now() - 1);
    }),
  };

  return { client, calls };
}

describe('ScanEngine sweep', () => {
  beforeEach(() => vi.useFakeTimers());
  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it('lists only symbols forming a trend and drops the rest', async () => {
    const universe = [symbolInfo('FORMUSDT'), symbolInfo('OLDUSDT')];
    const { client } = stubClient(
      // A ribbon that just aligned versus one that has been aligned all along.
      { FORMUSDT: ribbonFlipUp(), OLDUSDT: monotonicUp(300) },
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

  it('leaves a fresh trigger-pair cross out when the ribbon is tangled', async () => {
    // A short bounce inside a downtrend crosses 7 over 25 but aligns nothing else.
    const bounce = [...monotonicDown(280, 2_000, 2), ...Array.from({ length: 14 }, (_, i) => 1_440 + i * 3)];
    const universe = [symbolInfo('CHOPUSDT')];
    const { client } = stubClient({ CHOPUSDT: bounce }, universe);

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

    expect(completed[0]).toEqual([]);
    expect(engine.getAnalysis('CHOPUSDT', '1h')!.cross?.direction).toBe('UP');
    expect(engine.getAnalysis('CHOPUSDT', '1h')!.state).toBe('NEUTRAL');
    engine.stop();
  });

  it('tallies why symbols were excluded', async () => {
    const universe = [symbolInfo('OLDUSDT'), symbolInfo('SHORTUSDT')];
    const { client } = stubClient(
      { OLDUSDT: monotonicUp(300), SHORTUSDT: monotonicUp(120) },
      universe,
    );

    const engine = new ScanEngine({
      client,
      cache: new KlineCache(),
      callbacks: { onResult: () => {}, onProgress: () => {}, onCycleComplete: () => {} },
    });

    engine.start(settings);
    await vi.advanceTimersByTimeAsync(100);

    // Without these an empty table is indistinguishable from a failed scan.
    expect(engine.getProgress().excludedNotForming).toBe(1);
    expect(engine.getProgress().excludedInsufficientHistory).toBe(1);
    engine.stop();
  });

  it('reports every scanned symbol to the alert path, not just streamed ones', async () => {
    // Only watchlist symbols are streamed, so main-screen confirmations must arrive here.
    const universe = [symbolInfo('FORMUSDT')];
    const { client } = stubClient({ FORMUSDT: ribbonFlipUp() }, universe);

    const updates: SymbolUpdate[] = [];
    const engine = new ScanEngine({
      client,
      cache: new KlineCache(),
      callbacks: {
        onResult: () => {},
        onSymbolUpdate: (u) => updates.push(u),
        onProgress: () => {},
        onCycleComplete: () => {},
      },
    });

    engine.start(settings);
    await vi.advanceTimersByTimeAsync(100);

    expect(updates.map((u) => u.symbol)).toEqual(['FORMUSDT']);
    expect(updates[0]!.previousMtf).toBeNull();
    engine.stop();
  });

  it('confirms across timeframes and raises exactly one multi-timeframe alert', async () => {
    const universe = [symbolInfo('FORMUSDT')];
    const { client } = stubClient({ FORMUSDT: ribbonFlipUp() }, universe);

    const updates: SymbolUpdate[] = [];
    const engine = new ScanEngine({
      client,
      cache: new KlineCache(),
      callbacks: {
        onResult: () => {},
        onSymbolUpdate: (u) => updates.push(u),
        onProgress: () => {},
        onCycleComplete: () => {},
      },
    });

    engine.start({ ...settings, enabledTimeframes: ['1h', '4h'] });
    await vi.advanceTimersByTimeAsync(100);

    const update = updates[0]!;
    expect(update.currentMtf).toMatchObject({ direction: 'UP', timeframes: ['1h', '4h'] });

    const alerts = evaluateAlerts({
      ...update,
      isWatched: false,
      settings: { ...settings, enabledTimeframes: ['1h', '4h'] },
    });
    expect(alerts.filter((a) => a.type === 'MTF_TREND')).toHaveLength(1);
    engine.stop();
  });

  it('counts a failing symbol without aborting the sweep', async () => {
    const universe = [symbolInfo('BADUSDT'), symbolInfo('FORMUSDT')];
    const { client } = stubClient({ FORMUSDT: ribbonFlipUp() }, universe);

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
    const { client, calls } = stubClient({ FORMUSDT: ribbonFlipUp() }, universe);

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

  it('drops cached results when the ribbon settings change', async () => {
    const universe = [symbolInfo('FORMUSDT')];
    const { client } = stubClient({ FORMUSDT: ribbonFlipUp() }, universe);

    const engine = new ScanEngine({
      client,
      cache: new KlineCache(),
      callbacks: { onResult: () => {}, onProgress: () => {}, onCycleComplete: () => {} },
    });

    engine.start(settings);
    await vi.advanceTimersByTimeAsync(100);
    expect(engine.getResults()).toHaveLength(1);

    engine.updateSettings({ ...settings, emaPeriods: [5, 20, 60, 120, 240] });

    expect(engine.getResults()).toHaveLength(0);
    expect(engine.getAnalysis('FORMUSDT', '1h')).toBeUndefined();
    engine.stop();
  });

  it('skips a tick while a cycle is still running', async () => {
    const universe = [symbolInfo('FORMUSDT')];
    const { client } = stubClient({ FORMUSDT: ribbonFlipUp() }, universe);

    let release: (() => void) | undefined;
    (client.fetchKlines as unknown as ReturnType<typeof vi.fn>).mockImplementation(async () => {
      await new Promise<void>((resolve) => {
        release = resolve;
      });
      return anchored(ribbonFlipUp(), Date.now() - 1);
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
    const series = Object.fromEntries(universe.map((s) => [s.symbol, monotonicUp(300)]));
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

/**
 * A client stub that also serves batches. Symbols in `failing`, or with no canned series,
 * come back as per-item errors, the way the API reports an ineligible or unavailable one.
 */
function batchClient(
  series: Record<string, number[]>,
  universe: SymbolInfo[],
  failing: ReadonlySet<string> = new Set(),
) {
  const singles: string[] = [];
  const batches: Array<{ timeframe: Timeframe; symbols: readonly string[] }> = [];
  const served = (symbol: string) => !failing.has(symbol) && series[symbol] !== undefined;

  const client: MarketDataSource = {
    queue: new RequestGate(),
    fetchUniverse: vi.fn(async () => universe),
    fetchKlines: vi.fn(async (symbol: string) => {
      singles.push(symbol);
      const closes = series[symbol];
      if (!closes) throw new Error(`no series for ${symbol}`);
      return anchored(closes, Date.now() - 1);
    }),
    fetchKlinesBatch: vi.fn(async (timeframe: Timeframe, symbols: readonly string[]) => {
      batches.push({ timeframe, symbols });
      return {
        timeframe,
        series: symbols.filter(served).map((symbol) => ({
          symbol,
          candles: anchored(series[symbol]!, Date.now() - 1),
          cached: true,
        })),
        errors: symbols
          .filter((symbol) => !served(symbol))
          .map((symbol) => ({ symbol, code: 'service_unavailable', message: 'upstream unavailable' })),
      };
    }),
  };

  return { client, singles, batches };
}

describe('ScanEngine batched sweep', () => {
  beforeEach(() => vi.useFakeTimers());
  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  // The reason batching exists: one request per series is ~2,200 requests for this
  // universe, several times what one address may send in a minute.
  it('sweeps 444 symbols across five timeframes in at most 50 requests', async () => {
    const universe = Array.from({ length: 444 }, (_, i) => symbolInfo(`S${i}USDT`));
    const closes = monotonicUp(300);
    const series = Object.fromEntries(universe.map((s) => [s.symbol, closes]));
    const { client, singles, batches } = batchClient(series, universe);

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

    engine.start({ ...settings, enabledTimeframes: TIMEFRAMES });
    await vi.advanceTimersByTimeAsync(1_000);

    expect(cycles).toBe(1);
    expect(batches.length).toBeLessThanOrEqual(50);
    expect(Math.max(...batches.map((b) => b.symbols.length))).toBeLessThanOrEqual(50);
    expect(new Set(batches.map((b) => b.timeframe))).toEqual(new Set(TIMEFRAMES));
    expect(singles).toEqual([]);
    expect(engine.getProgress().processed).toBe(444);
    engine.stop();
  });

  // A cold start must not hold every row back until the whole market is fetched.
  it('classifies the first chunk before fetching the rest of the universe', async () => {
    const universe = Array.from({ length: 120 }, (_, i) => symbolInfo(`S${i}USDT`));
    const series = Object.fromEntries(universe.map((s) => [s.symbol, ribbonFlipUp()]));
    const { client, batches } = batchClient(series, universe);

    let batchesAtFirstResult: number | null = null;
    const engine = new ScanEngine({
      client,
      cache: new KlineCache(),
      callbacks: {
        onResult: () => {
          batchesAtFirstResult ??= batches.length;
        },
        onProgress: () => {},
        onCycleComplete: () => {},
      },
    });

    engine.start({ ...settings, enabledTimeframes: TIMEFRAMES });
    await vi.advanceTimersByTimeAsync(1_000);

    expect(batchesAtFirstResult).toBe(TIMEFRAMES.length);
    expect(batches).toHaveLength(TIMEFRAMES.length * 3);
    expect(engine.getProgress().processed).toBe(120);
    engine.stop();
  });

  it('reads a symbol the batch could not serve through the single-series path', async () => {
    const universe = [symbolInfo('FORMUSDT'), symbolInfo('FLAKYUSDT')];
    const { client, singles } = batchClient(
      { FORMUSDT: ribbonFlipUp(), FLAKYUSDT: monotonicUp(300) },
      universe,
      new Set(['FLAKYUSDT']),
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

    expect(singles).toEqual(['FLAKYUSDT']);
    expect(completed[0]!.map((r) => r.symbol)).toEqual(['FORMUSDT']);
    expect(engine.getProgress().errored).toBe(0);
    engine.stop();
  });

  it('falls back to single reads when the backend has no batch route', async () => {
    const universe = [symbolInfo('FORMUSDT'), symbolInfo('OLDUSDT')];
    const { client, singles, batches } = batchClient(
      { FORMUSDT: ribbonFlipUp(), OLDUSDT: monotonicUp(300) },
      universe,
    );
    (client.fetchKlinesBatch as unknown as ReturnType<typeof vi.fn>).mockImplementation(
      async (timeframe: Timeframe, symbols: readonly string[]) => {
        batches.push({ timeframe, symbols });
        return null;
      },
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

    expect(batches).toHaveLength(1);
    expect([...singles].sort()).toEqual(['FORMUSDT', 'OLDUSDT']);
    expect(completed[0]!.map((r) => r.symbol)).toEqual(['FORMUSDT']);
    engine.stop();
  });

  it('asks only for series that are missing or stale', async () => {
    const universe = [symbolInfo('FORMUSDT')];
    const { client, batches } = batchClient({ FORMUSDT: ribbonFlipUp() }, universe);

    const engine = new ScanEngine({
      client,
      cache: new KlineCache(),
      callbacks: { onResult: () => {}, onProgress: () => {}, onCycleComplete: () => {} },
    });

    engine.start(settings);
    await vi.advanceTimersByTimeAsync(100);
    expect(batches).toHaveLength(1);

    // The next tick lands inside the same 1h candle: nothing is stale, so no batch.
    await vi.advanceTimersByTimeAsync(60_000);
    expect(batches).toHaveLength(1);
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
   * symbol/timeframe, re-evaluates the whole symbol's confirmation, and publishes the diff
   * the alert engine reads. This is the path the WebSocket layer drives in the browser.
   */
  it('reclassifies on candle close and completes a confirmation without a rescan', async () => {
    const universe = [symbolInfo('MOVEUSDT')];
    // A long decline: the ribbon is aligned down, so nothing is forming.
    const declining = monotonicDown(300, 2_000, 2);
    const { client } = stubClient({ MOVEUSDT: declining }, universe);

    const engine = new ScanEngine({
      client,
      cache: new KlineCache(),
      callbacks: { onResult: () => {}, onProgress: () => {}, onCycleComplete: () => {} },
    });

    engine.start(settings);
    await vi.advanceTimersByTimeAsync(100);
    expect(engine.getResults()).toHaveLength(0);

    // Non-forming symbols stay out of the screener list but remain resolvable for the
    // workstation watchlist / focus pane.
    const known = engine.getKnownResult('MOVEUSDT');
    expect(known).not.toBeNull();
    expect(known!.symbol).toBe('MOVEUSDT');
    expect(known!.formingTimeframes).toHaveLength(0);
    expect(engine.getKnownResults().map((r) => r.symbol)).toContain('MOVEUSDT');

    // Now push closed candles that rally hard enough to flip the whole ribbon.
    let last: SymbolUpdate | null = null;
    let openTime = Date.now();
    let price = declining[declining.length - 1]!;

    for (let i = 0; i < 60; i++) {
      price += 40;
      openTime += HOUR;
      last = engine.applyClosedCandle('MOVEUSDT', '1h', {
        openTime,
        open: price - 40,
        high: price,
        low: price - 40,
        close: price,
        volume: 1,
        closeTime: openTime + HOUR - 1,
      });
      if (last?.current['1h']?.state === 'FORMING_UP') break;
    }

    expect(last!.current['1h']!.state).toBe('FORMING_UP');
    expect(engine.getResults().map((r) => r.symbol)).toEqual(['MOVEUSDT']);

    // One enabled timeframe cannot reach the threshold, so no alert is raised — the
    // screener updates silently, which is exactly the noise reduction being tested.
    expect(last!.currentMtf).toBeNull();
    expect(evaluateAlerts({ ...last!, isWatched: false, settings })).toHaveLength(0);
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

    expect(outcome).toBeNull();
    engine.stop();
  });
});
