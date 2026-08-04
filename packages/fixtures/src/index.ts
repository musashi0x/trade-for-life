import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import type {
  Candle,
  CrossInfo,
  MtfConfirmation,
  ScannerSettings,
  SymbolInfo,
  Timeframe,
  TimeframeAnalysis,
} from '@trade-for-life/contracts';

/**
 * Golden vectors shared by the TypeScript and Go indicator suites.
 *
 * The JSON under `vectors/` is the reference both implementations assert against. It is
 * generated once from the TypeScript implementation and then frozen — see README.md for
 * the rule and the regeneration procedure.
 */

const VECTORS_DIR = fileURLToPath(new URL('../vectors/', import.meta.url));

/**
 * Non-finite numbers are stored as sentinel strings, because `JSON.stringify` renders them
 * as `null` and Go would then decode a silent `0`. `emaDistance` is `Infinity` whenever a
 * series is too short to produce EMAs, so this path is exercised by real vectors.
 *
 * The caveat: a genuine string field whose value is exactly `"Infinity"`, `"-Infinity"`, or
 * `"NaN"` would be turned into a number. No field in these vectors carries such a value.
 */
function decodeNonFinite(_key: string, value: unknown): unknown {
  if (value === 'Infinity') return Number.POSITIVE_INFINITY;
  if (value === '-Infinity') return Number.NEGATIVE_INFINITY;
  if (value === 'NaN') return Number.NaN;
  return value;
}

function load<T>(file: string): T {
  return JSON.parse(readFileSync(`${VECTORS_DIR}${file}`, 'utf8'), decodeNonFinite) as T;
}

/** A named close-price series, and the candle spacing it is expanded with. */
export interface SeriesVector {
  /** Human-readable note on what shape this series has and why it exists. */
  description: string;
  /** Milliseconds between consecutive candle open times. */
  stepMs: number;
  closes: number[];
}

/**
 * One exponential-moving-average case.
 *
 * `values` is index-aligned with the input closes; `null` marks an index before the
 * average has seeded, which the TypeScript side represents as `undefined`.
 */
export interface EmaVector {
  name: string;
  /** Name in `series.json`, or `null` when the case carries its own inline closes. */
  series: string | null;
  closes: number[] | null;
  period: number;
  insufficientData: boolean;
  values: (number | null)[];
}

/** Config passed to `classifyTrend`, mirroring `TrendConfig`. */
export interface TrendVectorConfig {
  emaPeriods: number[];
  formationWindow: number;
  touchThreshold: number;
  alignmentLookback?: number;
}

/** One trend-classification case: a named series plus the full expected analysis. */
export interface TrendVector {
  name: string;
  series: string;
  timeframe: Timeframe;
  config: TrendVectorConfig;
  expected: TimeframeAnalysis;
}

/**
 * One `findLastCross` case.
 *
 * These use the trigger pair directly rather than the full ribbon, because the series they
 * cover are far too short to classify.
 */
export interface CrossVector {
  name: string;
  series: string;
  fastPeriod: number;
  slowPeriod: number;
  expected: CrossInfo | null;
}

export type MtfVectorSettings = Pick<
  ScannerSettings,
  'enabledTimeframes' | 'minAlignedTimeframes' | 'anchorTimeframe'
>;

/**
 * One multi-timeframe confirmation case.
 *
 * The input analyses are stored fully materialized rather than as series references, so
 * `evaluateMtf` can be tested as the pure function it is without recomputing indicators.
 */
export interface MtfVector {
  name: string;
  analyses: Partial<Record<Timeframe, TimeframeAnalysis>>;
  settings: MtfVectorSettings;
  expected: MtfConfirmation | null;
}

/** The arguments of one `buildScanResult` call. */
export interface ScreenerRowInput {
  info: SymbolInfo;
  analyses: Partial<Record<Timeframe, TimeframeAnalysis>>;
  updatedAt: number;
  mtf: MtfConfirmation | null;
}

/**
 * One screener-row assembly case.
 *
 * `expected` holds only the derived fields: the rest of the row is a copy of `info`, and
 * asserting on a copy would report a divergence in the wrong place.
 */
export interface ScreenerRowVector extends ScreenerRowInput {
  name: string;
  description: string;
  expected: {
    formingTimeframes: Timeframe[];
    freshestCandlesSinceAlignment: number | null;
    hasFormingTimeframe: boolean;
    allInsufficientHistory: boolean;
  };
}

/**
 * One sort case. Rows are stored as `buildScanResult` inputs rather than as assembled rows
 * so that a change to the assembly cannot quietly rewrite what the sort is handed.
 */
export interface ScreenerSortVector {
  name: string;
  description: string;
  key: 'recency' | 'volume' | 'change';
  rows: ScreenerRowInput[];
  /** Symbols in the order the sort produces them. */
  expected: string[];
}

export interface ScreenerVectors {
  rows: ScreenerRowVector[];
  sorts: ScreenerSortVector[];
}

/** Provenance recorded at generation time, so a stale golden set is recognisable. */
export interface VectorsMeta {
  generatedFrom: string;
  note: string;
  counts: { series: number; ema: number; trend: number; cross: number; mtf: number };
  screener: { rows: number; sorts: number };
}

export const series: Record<string, SeriesVector> = load('series.json');
export const emaVectors: EmaVector[] = load('ema.json');
export const trendVectors: TrendVector[] = load('trend.json');
export const crossVectors: CrossVector[] = load('cross.json');
export const mtfVectors: MtfVector[] = load('mtf.json');
export const screenerVectors: ScreenerVectors = load('screener.json');
export const meta: VectorsMeta = load('meta.json');

/** Returns a named series' closes, failing loudly rather than yielding `undefined`. */
export function closesOf(name: string): number[] {
  const vector = series[name];
  if (!vector) {
    throw new Error(
      `unknown fixture series "${name}"; known: ${Object.keys(series).sort().join(', ')}`,
    );
  }
  return vector.closes;
}

/**
 * Expands a named series into closed candles.
 *
 * Open, high, and low are derived so the candles are internally consistent; only `close`
 * drives the indicators. Both language suites must build candles this way or the trend
 * vectors will not reproduce.
 */
export function candlesOf(name: string): Candle[] {
  const vector = series[name];
  if (!vector) {
    throw new Error(
      `unknown fixture series "${name}"; known: ${Object.keys(series).sort().join(', ')}`,
    );
  }
  return makeCandles(vector.closes, vector.stepMs);
}

/** The canonical closes-to-candles expansion. Kept here so both suites share one definition. */
export function makeCandles(closes: readonly number[], stepMs: number): Candle[] {
  return closes.map((close, i) => {
    const openTime = i * stepMs;
    const open = i === 0 ? close : closes[i - 1]!;
    return {
      openTime,
      open,
      high: Math.max(open, close) * 1.001,
      low: Math.min(open, close) * 0.999,
      close,
      volume: 1_000,
      closeTime: openTime + stepMs - 1,
    };
  });
}
