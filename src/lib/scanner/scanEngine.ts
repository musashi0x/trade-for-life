import type {
  ScanProgress,
  ScanResult,
  ScannerSettings,
  SymbolInfo,
  Timeframe,
  TimeframeAnalysis,
} from '@/types';
import { BinanceClient } from '@/lib/binance/client';
import { KlineCache } from '@/lib/binance/klineCache';
import { classifyTrend, type TrendConfig } from '@/lib/indicators/trend';
import { byDurationDesc } from '@/lib/timeframes';
import {
  MAX_CONCURRENT_REQUESTS,
  RESYNC_THRESHOLD_MS,
  SCAN_INTERVAL_MS,
  UNIVERSE_REFRESH_MS,
} from '@/lib/constants';
import { buildScanResult, hasFormingTimeframe } from './results';

export interface ScanEngineCallbacks {
  /** Fired as each symbol resolves, so rows stream into the table during a sweep. */
  onResult: (result: ScanResult) => void;
  onProgress: (progress: ScanProgress) => void;
  /** Fired at the end of a cycle with the complete, filtered result list. */
  onCycleComplete: (results: ScanResult[]) => void;
  onUniverseChange?: (universe: SymbolInfo[]) => void;
  onError?: (message: string) => void;
}

export interface ScanEngineOptions {
  client: BinanceClient;
  cache?: KlineCache;
  callbacks: ScanEngineCallbacks;
  now?: () => number;
}

function trendConfig(settings: ScannerSettings): TrendConfig {
  return {
    fastPeriod: settings.emaFastPeriod,
    slowPeriod: settings.emaSlowPeriod,
    formationWindow: settings.formationWindow,
    touchThreshold: settings.touchThreshold,
  };
}

/**
 * Drives the whole-market sweep.
 *
 * The cadence has two sources: a one-minute interval that rebuilds the list, and
 * candle-close events from the stream layer that recompute a single symbol/timeframe
 * immediately. The interval sweep leans on the kline cache so that, in steady state, it
 * only re-fetches the series whose candles have actually closed — that is what keeps a
 * ~400-symbol × 5-timeframe scan inside the Binance weight budget.
 */
export class ScanEngine {
  private readonly client: BinanceClient;
  private readonly cache: KlineCache;
  private readonly callbacks: ScanEngineCallbacks;
  private readonly now: () => number;

  private universe: SymbolInfo[] = [];
  private universeFetchedAt = 0;
  private settings: ScannerSettings | null = null;
  private results = new Map<string, ScanResult>();

  private cycleRunning = false;
  private paused = false;
  private intervalTimer: ReturnType<typeof setInterval> | null = null;
  private progress: ScanProgress = {
    phase: 'idle',
    processed: 0,
    total: 0,
    errored: 0,
    lastCompletedAt: null,
  };

  constructor(options: ScanEngineOptions) {
    this.client = options.client;
    this.now = options.now ?? (() => Date.now());
    this.cache = options.cache ?? new KlineCache(this.now);
    this.callbacks = options.callbacks;
  }

  getProgress(): ScanProgress {
    return { ...this.progress };
  }

  getUniverse(): SymbolInfo[] {
    return this.universe;
  }

  getResults(): ScanResult[] {
    return [...this.results.values()];
  }

  getAnalysis(symbol: string, timeframe: Timeframe): TimeframeAnalysis | undefined {
    return this.results.get(symbol)?.analyses[timeframe];
  }

  isRunning(): boolean {
    return this.intervalTimer !== null && !this.paused;
  }

  private setProgress(patch: Partial<ScanProgress>): void {
    this.progress = { ...this.progress, ...patch };
    this.callbacks.onProgress(this.getProgress());
  }

  start(settings: ScannerSettings): void {
    this.settings = settings;
    this.paused = false;
    this.client.queue.resume();

    if (this.intervalTimer === null) {
      this.intervalTimer = setInterval(() => {
        void this.tick();
      }, SCAN_INTERVAL_MS);
    }
    void this.tick();
  }

  updateSettings(settings: ScannerSettings): void {
    const previous = this.settings;
    this.settings = settings;

    // EMA parameters change what every cached classification means, but not the candle
    // data itself, so the cache stays valid and only the results are dropped.
    const periodsChanged =
      previous !== null &&
      (previous.emaFastPeriod !== settings.emaFastPeriod ||
        previous.emaSlowPeriod !== settings.emaSlowPeriod ||
        previous.formationWindow !== settings.formationWindow ||
        previous.touchThreshold !== settings.touchThreshold);

    if (periodsChanged) this.results.clear();
  }

  pause(): void {
    this.paused = true;
    // Halts outbound REST work immediately rather than merely skipping the next tick.
    this.client.queue.pause();
    this.setProgress({ phase: 'paused' });
  }

  resume(): void {
    this.paused = false;
    this.client.queue.resume();
    this.setProgress({ phase: 'idle' });
    void this.tick();
  }

  stop(): void {
    if (this.intervalTimer !== null) {
      clearInterval(this.intervalTimer);
      this.intervalTimer = null;
    }
    this.client.queue.pause();
    this.setProgress({ phase: 'idle' });
  }

  /** Called on tab refocus: a throttled background tab can miss interval ticks. */
  resyncIfStale(): void {
    if (this.paused || this.cycleRunning) return;
    const last = this.progress.lastCompletedAt;
    if (last === null || this.now() - last > RESYNC_THRESHOLD_MS) void this.tick();
  }

  private async ensureUniverse(settings: ScannerSettings): Promise<SymbolInfo[]> {
    const stale = this.now() - this.universeFetchedAt > UNIVERSE_REFRESH_MS;
    if (this.universe.length > 0 && !stale) return this.universe;

    const universe = await this.client.fetchUniverse({
      minQuoteVolume24h: settings.minQuoteVolume24h,
    });
    this.universe = universe;
    this.universeFetchedAt = this.now();

    // Drop rows for symbols that no longer qualify, so delisted pairs cannot linger.
    const live = new Set(universe.map((s) => s.symbol));
    for (const symbol of [...this.results.keys()]) {
      if (!live.has(symbol)) this.results.delete(symbol);
    }

    this.callbacks.onUniverseChange?.(universe);
    return universe;
  }

  /** Runs one sweep. Overlapping ticks are skipped rather than queued. */
  private async tick(): Promise<void> {
    if (this.cycleRunning || this.paused || !this.settings) return;

    const settings = this.settings;
    this.cycleRunning = true;
    this.setProgress({ phase: 'scanning', processed: 0, errored: 0 });

    try {
      const universe = await this.ensureUniverse(settings);
      // Longest timeframe first: those signals matter most and their cached series are
      // the cheapest to keep fresh.
      const timeframes = [...settings.enabledTimeframes].sort(byDurationDesc);

      this.setProgress({ total: universe.length });

      let processed = 0;
      let errored = 0;
      let cursor = 0;

      const scanOne = async (info: SymbolInfo): Promise<void> => {
        try {
          const analyses = await this.analyzeSymbol(info.symbol, timeframes, settings);
          const result = buildScanResult(info, analyses, this.now());

          if (hasFormingTimeframe(result)) {
            this.results.set(info.symbol, result);
            this.callbacks.onResult(result);
          } else {
            this.results.delete(info.symbol);
          }
        } catch (error) {
          // One bad symbol must not abort the sweep; it is counted and skipped.
          errored += 1;
          this.callbacks.onError?.(
            `${info.symbol}: ${error instanceof Error ? error.message : 'scan failed'}`,
          );
        }

        processed += 1;
        this.setProgress({ processed, errored });
      };

      // Symbols are scanned by a pool of workers rather than one at a time. Awaiting each
      // symbol in turn would make a cold-start sweep round-trip-bound — thousands of
      // sequential requests — even though the weight budget has room. The request queue
      // is what actually enforces the concurrency and weight limits.
      const workers = Array.from(
        { length: Math.min(MAX_CONCURRENT_REQUESTS, universe.length) },
        async () => {
          while (cursor < universe.length && !this.paused) {
            const info = universe[cursor++];
            if (info) await scanOne(info);
          }
        },
      );
      await Promise.all(workers);

      this.setProgress({ phase: 'idle', lastCompletedAt: this.now() });
      this.callbacks.onCycleComplete(this.getResults());
    } finally {
      this.cycleRunning = false;
    }
  }

  private async analyzeSymbol(
    symbol: string,
    timeframes: readonly Timeframe[],
    settings: ScannerSettings,
  ): Promise<Partial<Record<Timeframe, TimeframeAnalysis>>> {
    const analyses: Partial<Record<Timeframe, TimeframeAnalysis>> = {};
    const config = trendConfig(settings);

    for (const timeframe of timeframes) {
      let candles = this.cache.get(symbol, timeframe);

      if (!candles || this.cache.isStale(symbol, timeframe)) {
        candles = await this.client.fetchKlines(symbol, timeframe);
        this.cache.set(symbol, timeframe, candles);
      }

      analyses[timeframe] = classifyTrend(candles, timeframe, config);
    }

    return analyses;
  }

  /**
   * Recomputes a single symbol/timeframe after a candle closed on the stream.
   * Returns the previous and current analysis so the alert engine can diff them.
   */
  applyClosedCandle(
    symbol: string,
    timeframe: Timeframe,
    candle: Parameters<KlineCache['appendClosedCandle']>[2],
  ): { previous?: TimeframeAnalysis; current?: TimeframeAnalysis; result?: ScanResult } {
    if (!this.settings) return {};

    const candles = this.cache.appendClosedCandle(symbol, timeframe, candle);
    if (!candles) return {}; // Nothing cached yet; the next sweep will pick it up.

    const previous = this.results.get(symbol)?.analyses[timeframe];
    const current = classifyTrend(candles, timeframe, trendConfig(this.settings));

    const info =
      this.universe.find((s) => s.symbol === symbol) ??
      (this.results.get(symbol) as SymbolInfo | undefined);
    if (!info) return { previous, current };

    const existing = this.results.get(symbol);
    const analyses = { ...(existing?.analyses ?? {}), [timeframe]: current };
    const result = buildScanResult(info, analyses, this.now());

    if (hasFormingTimeframe(result)) {
      this.results.set(symbol, result);
      this.callbacks.onResult(result);
    } else {
      this.results.delete(symbol);
    }

    return { previous, current, result };
  }
}
