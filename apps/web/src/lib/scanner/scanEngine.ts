import type {
  Candle,
  KlinesBatchResponse,
  MtfConfirmation,
  ScanProgress,
  ScanResult,
  ScannerSettings,
  SymbolInfo,
  Timeframe,
  TimeframeAnalysis,
} from '@/types';
import { KlineCache } from '@/lib/binance/klineCache';
import { classifyTrend, type TrendConfig } from '@/lib/indicators/trend';
import { evaluateMtf } from '@/lib/indicators/mtf';
import { byDurationDesc } from '@/lib/timeframes';
import {
  KLINES_BATCH_SIZE,
  MAX_CONCURRENT_REQUESTS,
  RESYNC_THRESHOLD_MS,
  SCAN_INTERVAL_MS,
  UNIVERSE_REFRESH_MS,
} from '@/lib/constants';
import { buildScanResult, hasFormingTimeframe, isAllInsufficientHistory } from './results';

/**
 * Everything the alert engine needs to diff one symbol between two evaluations.
 *
 * Alerts are symbol-scoped rather than timeframe-scoped now that confirmation spans
 * timeframes, so the whole analysis map travels together.
 */
export interface SymbolUpdate {
  symbol: string;
  previous: Partial<Record<Timeframe, TimeframeAnalysis>>;
  current: Partial<Record<Timeframe, TimeframeAnalysis>>;
  previousMtf: MtfConfirmation | null;
  currentMtf: MtfConfirmation | null;
  result?: ScanResult;
}

export interface ScanEngineCallbacks {
  /** Fired as each symbol resolves, so rows stream into the table during a sweep. */
  onResult: (result: ScanResult) => void;
  /**
   * Fired for every symbol whose analyses were recomputed, on both the sweep and the
   * candle-close path. The sweep must fire it too: the stream only carries watchlist
   * symbols, so main-screen multi-timeframe alerts would otherwise never be raised.
   */
  onSymbolUpdate?: (update: SymbolUpdate) => void;
  onProgress: (progress: ScanProgress) => void;
  /** Fired at the end of a cycle with the complete, filtered result list. */
  onCycleComplete: (results: ScanResult[]) => void;
  onUniverseChange?: (universe: SymbolInfo[]) => void;
  onError?: (message: string) => void;
}

/**
 * What the engine needs from whatever supplies candles.
 *
 * Declared structurally rather than as a concrete class so the engine does not care where
 * the data comes from. Today that is the Go API; it was the browser's own Binance proxy,
 * and the switch was a one-line change here precisely because of this boundary.
 */
export interface MarketDataSource {
  /** Bounded-concurrency gate the engine pauses and resumes with the scan. */
  queue: {
    pause: () => void;
    resume: () => void;
    isPaused: () => boolean;
  };
  fetchUniverse: (options: { minQuoteVolume24h: number }) => Promise<SymbolInfo[]>;
  fetchKlines: (symbol: string, timeframe: Timeframe) => Promise<Candle[]>;
  /**
   * Many series of one timeframe per request. Optional: a source without it is swept one
   * series per request, exactly as before. Resolving to null means the backend has no
   * batch route and the sweep should read singly.
   */
  fetchKlinesBatch?: (
    timeframe: Timeframe,
    symbols: readonly string[],
  ) => Promise<KlinesBatchResponse | null>;
}

export interface ScanEngineOptions {
  client: MarketDataSource;
  cache?: KlineCache;
  callbacks: ScanEngineCallbacks;
  now?: () => number;
}

function trendConfig(settings: ScannerSettings, alignmentLookback?: number): TrendConfig {
  return {
    emaPeriods: settings.emaPeriods,
    formationWindow: settings.formationWindow,
    touchThreshold: settings.touchThreshold,
    alignmentLookback,
  };
}

/**
 * How far back a cycle may walk when measuring alignment age.
 *
 * The classifier only needs `formationWindow + 1` candles to tell a forming trend from an
 * established one; everything beyond that is precision on a number the UI shows but does
 * not act on. When a cycle runs long, that precision is the first thing to drop — the
 * result is a `saturated` count rather than a wrong state.
 */
export const BUDGET_ALIGNMENT_LOOKBACK = (settings: ScannerSettings): number =>
  settings.formationWindow + 1;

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
  private readonly client: MarketDataSource;
  private readonly cache: KlineCache;
  private readonly callbacks: ScanEngineCallbacks;
  private readonly now: () => number;

  private universe: SymbolInfo[] = [];
  private universeFetchedAt = 0;
  private settings: ScannerSettings | null = null;
  private results = new Map<string, ScanResult>();
  /**
   * Every symbol's last analyses and confirmation, including symbols absent from
   * `results`. A symbol that drops out of the screener still needs its previous state
   * kept, or re-entering would read as a first sighting and re-alert.
   */
  private analysesBySymbol = new Map<string, Partial<Record<Timeframe, TimeframeAnalysis>>>();
  private mtfBySymbol = new Map<string, MtfConfirmation | null>();

  private cycleRunning = false;
  private paused = false;
  private intervalTimer: ReturnType<typeof setInterval> | null = null;
  private progress: ScanProgress = {
    phase: 'idle',
    processed: 0,
    total: 0,
    errored: 0,
    excludedNotForming: 0,
    excludedInsufficientHistory: 0,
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

  /**
   * Last-known row for a symbol even when it is not forming (and therefore absent from
   * `getResults`). The workstation needs this for the watchlist tab and for focusing an
   * alert on a pair that has already left the forming list.
   */
  getKnownResult(symbol: string): ScanResult | null {
    const analyses = this.analysesBySymbol.get(symbol);
    if (!analyses) return this.results.get(symbol) ?? null;

    const info =
      this.universe.find((s) => s.symbol === symbol) ??
      this.results.get(symbol) ??
      null;
    if (!info) return null;

    return buildScanResult(
      info,
      analyses,
      this.now(),
      this.mtfBySymbol.get(symbol) ?? null,
    );
  }

  /**
   * Every symbol the engine has classified this session, forming or not. Used to resolve
   * focus/watchlist without re-scanning.
   */
  getKnownResults(): ScanResult[] {
    const out: ScanResult[] = [];
    for (const symbol of this.analysesBySymbol.keys()) {
      const row = this.getKnownResult(symbol);
      if (row) out.push(row);
    }
    return out;
  }

  getAnalysis(symbol: string, timeframe: Timeframe): TimeframeAnalysis | undefined {
    return this.analysesBySymbol.get(symbol)?.[timeframe];
  }

  getMtf(symbol: string): MtfConfirmation | null {
    return this.mtfBySymbol.get(symbol) ?? null;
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
      (previous.emaPeriods.join() !== settings.emaPeriods.join() ||
        previous.formationWindow !== settings.formationWindow ||
        previous.touchThreshold !== settings.touchThreshold ||
        previous.minAlignedTimeframes !== settings.minAlignedTimeframes ||
        previous.anchorTimeframe !== settings.anchorTimeframe);

    if (periodsChanged) {
      this.results.clear();
      this.analysesBySymbol.clear();
      this.mtfBySymbol.clear();
    }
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
    for (const symbol of [...this.analysesBySymbol.keys()]) {
      if (live.has(symbol)) continue;
      this.analysesBySymbol.delete(symbol);
      this.mtfBySymbol.delete(symbol);
    }

    this.callbacks.onUniverseChange?.(universe);
    return universe;
  }

  /** Runs one sweep. Overlapping ticks are skipped rather than queued. */
  private async tick(): Promise<void> {
    if (this.cycleRunning || this.paused || !this.settings) return;

    const settings = this.settings;
    const cycleStartedAt = this.now();
    this.cycleRunning = true;
    this.setProgress({
      phase: 'scanning',
      processed: 0,
      errored: 0,
      excludedNotForming: 0,
      excludedInsufficientHistory: 0,
    });

    try {
      const universe = await this.ensureUniverse(settings);
      // Longest timeframe first: those signals matter most and their cached series are
      // the cheapest to keep fresh.
      const timeframes = [...settings.enabledTimeframes].sort(byDurationDesc);

      this.setProgress({ total: universe.length });

      let processed = 0;
      let errored = 0;
      let excludedNotForming = 0;
      let excludedInsufficientHistory = 0;
      let cursor = 0;

      const scanOne = async (info: SymbolInfo): Promise<void> => {
        try {
          // A cycle that has already overrun its interval stops paying for exact
          // alignment ages; the states it reports stay correct either way.
          const overBudget = this.now() - cycleStartedAt > SCAN_INTERVAL_MS;
          const analyses = await this.analyzeSymbol(
            info.symbol,
            timeframes,
            settings,
            overBudget ? BUDGET_ALIGNMENT_LOOKBACK(settings) : undefined,
          );

          const update = this.commit(info, analyses, settings);

          if (!update.result) {
            if (isAllInsufficientHistory(analyses)) excludedInsufficientHistory += 1;
            else excludedNotForming += 1;
          }
        } catch (error) {
          // One bad symbol must not abort the sweep; it is counted and skipped.
          errored += 1;
          this.callbacks.onError?.(
            `${info.symbol}: ${error instanceof Error ? error.message : 'scan failed'}`,
          );
        }

        processed += 1;
        this.setProgress({ processed, errored, excludedNotForming, excludedInsufficientHistory });
      };

      // The universe is fetched and classified one batch-sized chunk at a time rather than
      // all fetched first. The request count is the same either way; what changes is that
      // a cold start shows its first rows after one chunk's batches instead of after every
      // series in the market, which under the rate limit is tens of seconds.
      let batchSupported = true;
      for (let start = 0; start < universe.length && !this.paused; start += KLINES_BATCH_SIZE) {
        const chunk = universe.slice(start, start + KLINES_BATCH_SIZE);
        if (batchSupported) {
          batchSupported = await this.prefetch(
            chunk.map((s) => s.symbol),
            timeframes,
          );
        }

        // Symbols are scanned by a pool of workers rather than one at a time, so the
        // single-read fallback is not round-trip-bound. The request queue is what actually
        // enforces the concurrency and weight limits.
        cursor = 0;
        const workers = Array.from(
          { length: Math.min(MAX_CONCURRENT_REQUESTS, chunk.length) },
          async () => {
            while (cursor < chunk.length && !this.paused) {
              const info = chunk[cursor++];
              if (info) await scanOne(info);
            }
          },
        );
        await Promise.all(workers);
      }

      this.setProgress({ phase: 'idle', lastCompletedAt: this.now() });
      this.callbacks.onCycleComplete(this.getResults());
    } catch (error) {
      // A failure that took down the whole sweep rather than one symbol — in practice the
      // universe fetch, which runs before any per-symbol error handling exists. Reporting
      // it here is what keeps the UI from sitting on `scanning` forever, and stops the
      // rejection from escaping the `void this.tick()` callers as an unhandled one.
      this.setProgress({ phase: 'idle' });
      this.callbacks.onError?.(error instanceof Error ? error.message : 'scan cycle failed');
    } finally {
      this.cycleRunning = false;
    }
  }

  /**
   * Fills the local cache with every missing or stale series, in batches, before the
   * per-symbol workers run.
   *
   * Without it a sweep is one request per symbol per timeframe — thousands on a cold start,
   * several times the per-address rate limit's allowance. A series a batch could not serve
   * is left uncached, so `analyzeSymbol` falls through to the single read for exactly that
   * series and a bad symbol is handled the way it always was.
   *
   * Resolves to false when the backend has no batch route, so the sweep stops asking.
   */
  private async prefetch(
    symbols: readonly string[],
    timeframes: readonly Timeframe[],
  ): Promise<boolean> {
    const fetchBatch = this.client.fetchKlinesBatch?.bind(this.client);
    if (!fetchBatch) return false;

    const jobs: Array<{ timeframe: Timeframe; symbols: string[] }> = [];
    for (const timeframe of timeframes) {
      const needed = symbols.filter(
        (symbol) => !this.cache.get(symbol, timeframe) || this.cache.isStale(symbol, timeframe),
      );
      for (let i = 0; i < needed.length; i += KLINES_BATCH_SIZE) {
        jobs.push({ timeframe, symbols: needed.slice(i, i + KLINES_BATCH_SIZE) });
      }
    }

    let cursor = 0;
    let unsupported = false;
    const workers = Array.from(
      { length: Math.min(MAX_CONCURRENT_REQUESTS, jobs.length) },
      async () => {
        while (cursor < jobs.length && !this.paused && !unsupported) {
          const job = jobs[cursor++]!;
          try {
            const response = await fetchBatch(job.timeframe, job.symbols);
            if (response === null) {
              unsupported = true;
              return;
            }
            for (const series of response.series) {
              this.cache.set(series.symbol, job.timeframe, series.candles);
            }
          } catch {
            // A failed batch leaves its series uncached; the per-symbol path reads them
            // singly and reports any that still fail.
          }
        }
      },
    );
    await Promise.all(workers);
    return !unsupported;
  }

  private async analyzeSymbol(
    symbol: string,
    timeframes: readonly Timeframe[],
    settings: ScannerSettings,
    alignmentLookback?: number,
  ): Promise<Partial<Record<Timeframe, TimeframeAnalysis>>> {
    const analyses: Partial<Record<Timeframe, TimeframeAnalysis>> = {};
    const config = trendConfig(settings, alignmentLookback);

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
   * Stores one symbol's freshly computed analyses, re-evaluates its confirmation, and
   * publishes both the row and the diff.
   *
   * Both entry points funnel through here so a candle close and a sweep produce exactly
   * the same transitions — otherwise a confirmation completed by the stream and one
   * completed by the sweep would alert differently.
   */
  private commit(
    info: SymbolInfo,
    analyses: Partial<Record<Timeframe, TimeframeAnalysis>>,
    settings: ScannerSettings,
  ): SymbolUpdate {
    const previous = this.analysesBySymbol.get(info.symbol) ?? {};
    const previousMtf = this.mtfBySymbol.get(info.symbol) ?? null;
    const currentMtf = evaluateMtf(analyses, settings);

    this.analysesBySymbol.set(info.symbol, analyses);
    this.mtfBySymbol.set(info.symbol, currentMtf);

    const result = buildScanResult(info, analyses, this.now(), currentMtf);
    const listed = hasFormingTimeframe(result);

    if (listed) {
      this.results.set(info.symbol, result);
      this.callbacks.onResult(result);
    } else {
      this.results.delete(info.symbol);
    }

    const update: SymbolUpdate = {
      symbol: info.symbol,
      previous,
      current: analyses,
      previousMtf,
      currentMtf,
      result: listed ? result : undefined,
    };

    this.callbacks.onSymbolUpdate?.(update);
    return update;
  }

  /**
   * Recomputes a single symbol/timeframe after a candle closed on the stream, then
   * re-evaluates the symbol's confirmation from the full analysis map — a close on one
   * timeframe can complete an agreement that the other timeframes were already half of.
   */
  applyClosedCandle(
    symbol: string,
    timeframe: Timeframe,
    candle: Parameters<KlineCache['appendClosedCandle']>[2],
  ): SymbolUpdate | null {
    if (!this.settings) return null;

    const candles = this.cache.appendClosedCandle(symbol, timeframe, candle);
    if (!candles) return null; // Nothing cached yet; the next sweep will pick it up.

    const current = classifyTrend(candles, timeframe, trendConfig(this.settings));

    const info =
      this.universe.find((s) => s.symbol === symbol) ??
      (this.results.get(symbol) as SymbolInfo | undefined);
    if (!info) return null;

    const analyses = { ...(this.analysesBySymbol.get(symbol) ?? {}), [timeframe]: current };
    return this.commit(info, analyses, this.settings);
  }
}
