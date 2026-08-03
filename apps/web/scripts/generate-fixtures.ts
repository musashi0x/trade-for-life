/**
 * Materializes the golden vectors in `packages/fixtures` from this app's indicator
 * implementation.
 *
 * The vectors are generated once and then frozen — regenerating to make a failing test
 * pass defeats the mechanism. See `packages/fixtures/README.md`.
 *
 * Run with: pnpm --filter @trade-for-life/web fixtures:generate
 */
import { mkdirSync, writeFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { ema } from '../src/lib/indicators/ema';
import { classifyTrend, findLastCross, type TrendConfig } from '../src/lib/indicators/trend';
import { evaluateMtf, type MtfSettings } from '../src/lib/indicators/mtf';
import {
  downThenUp,
  flatCloses,
  makeCandles,
  monotonicDown,
  monotonicUp,
  ribbonFlipDown,
  ribbonFlipUp,
  tangledAfterCross,
  upThenDown,
} from '../src/lib/indicators/generators';
import type { Timeframe, TimeframeAnalysis, TrendDirection, TrendState } from '@/types';

const OUT_DIR = fileURLToPath(new URL('../../../packages/fixtures/vectors/', import.meta.url));

const HOUR = 60 * 60_000;

const CONFIG: TrendConfig = {
  emaPeriods: [7, 25, 50, 100, 200],
  formationWindow: 5,
  touchThreshold: 0.0015,
};

/**
 * Every series the existing test suites feed to the indicators, named and pinned to the
 * exact generator arguments those tests use. Adding a case here is how the Go suite gains
 * coverage of a shape.
 */
const SERIES: Record<string, { description: string; stepMs: number; closes: number[] }> = {
  flat_300: {
    description: 'Flat closes: no ribbon ordering, no cross, distance stays zero.',
    stepMs: HOUR,
    closes: flatCloses(300),
  },
  monotonic_up_10: {
    description: 'Ten rising closes: too short to classify, exercises the history gate.',
    stepMs: HOUR,
    closes: monotonicUp(10),
  },
  monotonic_up_120: {
    description: 'Rising but shorter than the 200 period: insufficient history for the ribbon.',
    stepMs: HOUR,
    closes: monotonicUp(120),
  },
  monotonic_up_150: {
    description: 'Rising, still short of the longest period plus its seed.',
    stepMs: HOUR,
    closes: monotonicUp(150),
  },
  monotonic_up_249: {
    description: 'One candle short of the alignment lookback ceiling.',
    stepMs: HOUR,
    closes: monotonicUp(249),
  },
  monotonic_up_260: {
    description: 'Rising past the lookback ceiling, so alignment saturates.',
    stepMs: HOUR,
    closes: monotonicUp(260),
  },
  monotonic_up_300: {
    description: 'Steadily rising: whole ribbon in strict up order throughout, established.',
    stepMs: HOUR,
    closes: monotonicUp(300),
  },
  monotonic_down_300: {
    description: 'Mirror of monotonic_up_300: ribbon in strict down order throughout.',
    stepMs: HOUR,
    closes: monotonicDown(300),
  },
  monotonic_down_280_step2: {
    description: 'Declining at step 2, the lead-in used by the tangled bounce case.',
    stepMs: HOUR,
    closes: monotonicDown(280, 2_000, 2),
  },
  monotonic_down_300_step2: {
    description: 'Declining at step 2 over a full series.',
    stepMs: HOUR,
    closes: monotonicDown(300, 2_000, 2),
  },
  down_then_up_100_12: {
    description: 'Decline then rally: bullish trigger cross a known distance from the end.',
    stepMs: HOUR,
    closes: downThenUp(100, 12),
  },
  up_then_down_100_12: {
    description: 'Mirror of down_then_up_100_12: bearish trigger cross near the end.',
    stepMs: HOUR,
    closes: upThenDown(100, 12),
  },
  ribbon_flip_up: {
    description: 'Long decline then a rally steep enough to flip the whole ribbon up: FORMING_UP.',
    stepMs: HOUR,
    closes: ribbonFlipUp(),
  },
  ribbon_flip_up_260_32: {
    description: 'Ribbon flip with a longer rally, so the alignment ages past the window.',
    stepMs: HOUR,
    closes: ribbonFlipUp(260, 32),
  },
  ribbon_flip_up_260_60: {
    description: 'Ribbon flip with a much longer rally: established rather than forming.',
    stepMs: HOUR,
    closes: ribbonFlipUp(260, 60),
  },
  ribbon_flip_up_then_drop: {
    description:
      'ribbon_flip_up plus one hard down candle: the ribbon is still ordered up but price has fallen through the trigger line, so the formation is unconfirmed.',
    stepMs: HOUR,
    closes: (() => {
      const closes = ribbonFlipUp();
      return [...closes, closes.at(-1)! * 0.8];
    })(),
  },
  ribbon_flip_down: {
    description: 'Mirror of ribbon_flip_up: a rout that flips the whole ribbon down.',
    stepMs: HOUR,
    closes: ribbonFlipDown(),
  },
  tangled_after_cross: {
    description:
      'Long decline with a small late bounce: trigger pair crosses up while the longer EMAs stay descending. The case the ribbon rule exists to classify NEUTRAL.',
    stepMs: HOUR,
    closes: tangledAfterCross(),
  },
};

/** EMA cases. Inline-closes entries are the hand-computed anchors from `ema.test.ts`. */
const EMA_CASES: { name: string; series: string | null; closes: number[] | null; period: number }[] =
  [
    { name: 'hand_computed_period_3', series: null, closes: [1, 2, 3, 4, 5, 6, 7, 8, 9, 10], period: 3 },
    { name: 'hand_computed_period_5', series: null, closes: [2, 4, 6, 8, 10, 12], period: 5 },
    { name: 'index_alignment_period_4', series: null, closes: [10, 11, 12, 13, 14, 15], period: 4 },
    { name: 'too_short', series: null, closes: [1, 2], period: 5 },
    { name: 'exactly_period_long', series: null, closes: [1, 2, 3], period: 3 },
    ...['flat_300', 'monotonic_up_300', 'monotonic_down_300', 'ribbon_flip_up', 'tangled_after_cross']
      .flatMap((series) =>
        CONFIG.emaPeriods.map((period) => ({
          name: `${series}_p${period}`,
          series,
          closes: null,
          period,
        })),
      ),
    { name: 'monotonic_up_150_p200', series: 'monotonic_up_150', closes: null, period: 200 },
  ];

/** Trend cases, mirroring how `trend.test.ts` classifies each shape. */
const TREND_CASES: { name: string; series: string; timeframe: Timeframe; config: TrendConfig }[] = [
  { name: 'forming_up', series: 'ribbon_flip_up', timeframe: '1h', config: CONFIG },
  { name: 'forming_down', series: 'ribbon_flip_down', timeframe: '4h', config: CONFIG },
  { name: 'aged_past_window', series: 'ribbon_flip_up_260_32', timeframe: '1h', config: CONFIG },
  { name: 'established_up_from_flip', series: 'ribbon_flip_up_260_60', timeframe: '1h', config: CONFIG },
  { name: 'tangled_stays_neutral', series: 'tangled_after_cross', timeframe: '1h', config: CONFIG },
  { name: 'established_up', series: 'monotonic_up_300', timeframe: '1d', config: CONFIG },
  { name: 'established_down', series: 'monotonic_down_300', timeframe: '1d', config: CONFIG },
  { name: 'flat_neutral', series: 'flat_300', timeframe: '1h', config: CONFIG },
  { name: 'insufficient_history', series: 'monotonic_up_249', timeframe: '5m', config: CONFIG },
  {
    name: 'saturated_alignment',
    series: 'monotonic_up_260',
    timeframe: '5m',
    config: { ...CONFIG, alignmentLookback: 50 },
  },
  { name: 'short_series', series: 'monotonic_up_120', timeframe: '15m', config: CONFIG },
  {
    name: 'price_contradicts_alignment',
    series: 'ribbon_flip_up_then_drop',
    timeframe: '1h',
    config: CONFIG,
  },
  {
    // 260 candles clears the 250 floor but not 220 plus the settling margin.
    name: 'settling_margin_insufficient',
    series: 'monotonic_up_260',
    timeframe: '5m',
    config: { ...CONFIG, emaPeriods: [7, 25, 50, 100, 220] },
  },
];

/**
 * `findLastCross` cases. These use the trigger pair directly at 8/21 rather than the full
 * ribbon, mirroring `trend.test.ts` — the series involved are far too short to classify.
 */
const CROSS_CASES: { name: string; series: string; fastPeriod: number; slowPeriod: number }[] = [
  { name: 'bullish_cross', series: 'down_then_up_100_12', fastPeriod: 8, slowPeriod: 21 },
  { name: 'bearish_cross', series: 'up_then_down_100_12', fastPeriod: 8, slowPeriod: 21 },
  { name: 'never_crosses', series: 'monotonic_up_150', fastPeriod: 8, slowPeriod: 21 },
];

const ALL_TIMEFRAMES: Timeframe[] = ['5m', '15m', '1h', '4h', '1d'];

const MTF_SETTINGS: MtfSettings = {
  enabledTimeframes: ALL_TIMEFRAMES,
  minAlignedTimeframes: 2,
  anchorTimeframe: '1h',
};

/**
 * Builds just enough of an analysis for the confirmation rules to read, matching the
 * helper in `mtf.test.ts` so the vectors and the existing tests describe the same inputs.
 */
function syntheticAnalysis(
  timeframe: Timeframe,
  state: TrendState,
  options: { direction?: TrendDirection | null; since?: number; insufficient?: boolean } = {},
): TimeframeAnalysis {
  const direction =
    options.direction !== undefined
      ? options.direction
      : state === 'FORMING_UP' || state === 'ESTABLISHED_UP'
        ? 'UP'
        : state === 'FORMING_DOWN' || state === 'ESTABLISHED_DOWN'
          ? 'DOWN'
          : null;

  return {
    timeframe,
    state,
    emaValues: [5, 4, 3, 2, 1],
    alignment: {
      direction,
      candlesSinceAlignment: options.since ?? 1,
      alignedSinceCloseTime: 1_000,
      saturated: false,
    },
    crossedOnLastCandle: false,
    emaDistance: 0.01,
    inTouchBand: false,
    lastClose: 100,
    lastCandleOpenTime: 1_000,
    insufficientHistory: options.insufficient ?? false,
  };
}

function byTimeframe(...entries: TimeframeAnalysis[]): Partial<Record<Timeframe, TimeframeAnalysis>> {
  return Object.fromEntries(entries.map((a) => [a.timeframe, a]));
}

const MTF_CASES: { name: string; analyses: Partial<Record<Timeframe, TimeframeAnalysis>>; settings: MtfSettings }[] =
  [
    {
      name: 'confirms_with_anchor_and_forming',
      analyses: byTimeframe(
        syntheticAnalysis('1h', 'FORMING_UP'),
        syntheticAnalysis('4h', 'ESTABLISHED_UP'),
      ),
      settings: MTF_SETTINGS,
    },
    {
      name: 'no_forming_member_is_not_an_event',
      analyses: byTimeframe(
        syntheticAnalysis('1h', 'ESTABLISHED_UP'),
        syntheticAnalysis('4h', 'ESTABLISHED_UP'),
      ),
      settings: MTF_SETTINGS,
    },
    {
      name: 'intraday_pair_without_anchor_is_rejected',
      analyses: byTimeframe(
        syntheticAnalysis('5m', 'FORMING_UP'),
        syntheticAnalysis('15m', 'ESTABLISHED_UP'),
      ),
      settings: MTF_SETTINGS,
    },
    {
      name: 'single_timeframe_never_confirms',
      analyses: byTimeframe(syntheticAnalysis('1h', 'FORMING_UP')),
      settings: MTF_SETTINGS,
    },
    {
      name: 'opposing_directions_do_not_combine',
      analyses: byTimeframe(
        syntheticAnalysis('1h', 'FORMING_UP'),
        syntheticAnalysis('4h', 'ESTABLISHED_DOWN'),
      ),
      settings: MTF_SETTINGS,
    },
    {
      name: 'insufficient_history_member_is_skipped',
      analyses: byTimeframe(
        syntheticAnalysis('1h', 'FORMING_UP'),
        syntheticAnalysis('4h', 'ESTABLISHED_UP', { insufficient: true }),
      ),
      settings: MTF_SETTINGS,
    },
    {
      name: 'down_direction_confirms',
      analyses: byTimeframe(
        syntheticAnalysis('1h', 'FORMING_DOWN'),
        syntheticAnalysis('1d', 'ESTABLISHED_DOWN'),
      ),
      settings: MTF_SETTINGS,
    },
    {
      name: 'freshest_is_the_minimum_since_alignment',
      analyses: byTimeframe(
        syntheticAnalysis('1h', 'FORMING_UP', { since: 7 }),
        syntheticAnalysis('4h', 'ESTABLISHED_UP', { since: 2 }),
      ),
      settings: MTF_SETTINGS,
    },
    {
      name: 'anchor_above_enabled_falls_back_to_longest',
      analyses: byTimeframe(
        syntheticAnalysis('15m', 'FORMING_UP'),
        syntheticAnalysis('1h', 'ESTABLISHED_UP'),
      ),
      settings: { enabledTimeframes: ['5m', '15m', '1h'], minAlignedTimeframes: 2, anchorTimeframe: '4h' },
    },
    {
      name: 'three_aligned_with_higher_floor',
      analyses: byTimeframe(
        syntheticAnalysis('15m', 'FORMING_UP'),
        syntheticAnalysis('1h', 'ESTABLISHED_UP'),
        syntheticAnalysis('4h', 'ESTABLISHED_UP'),
      ),
      settings: { ...MTF_SETTINGS, minAlignedTimeframes: 3 },
    },
  ];

/**
 * `JSON.stringify` renders `Infinity` and `NaN` as `null`, which Go then decodes into a
 * silent `0` — the exact kind of divergence these vectors exist to catch. `emaDistance` is
 * `Infinity` whenever the series is too short to produce EMAs, so this is load-bearing.
 * Non-finite numbers are written as sentinel strings and decoded on both sides.
 */
function encodeNonFinite(_key: string, value: unknown): unknown {
  if (typeof value === 'number' && !Number.isFinite(value)) {
    return Number.isNaN(value) ? 'NaN' : value > 0 ? 'Infinity' : '-Infinity';
  }
  return value;
}

function write(file: string, value: unknown): void {
  writeFileSync(`${OUT_DIR}${file}`, `${JSON.stringify(value, encodeNonFinite, 2)}\n`, 'utf8');
}

mkdirSync(OUT_DIR, { recursive: true });

write('series.json', SERIES);

const emaVectors = EMA_CASES.map((testCase) => {
  const closes = testCase.closes ?? SERIES[testCase.series!]!.closes;
  const result = ema(closes, testCase.period);
  return {
    ...testCase,
    insufficientData: result.insufficientData,
    // `undefined` is not representable in JSON; `null` marks a not-yet-seeded index.
    values: result.values.map((v) => (v === undefined ? null : v)),
  };
});
write('ema.json', emaVectors);

const trendVectors = TREND_CASES.map((testCase) => {
  const source = SERIES[testCase.series]!;
  const candles = makeCandles(source.closes, source.stepMs);
  return {
    ...testCase,
    expected: classifyTrend(candles, testCase.timeframe, testCase.config),
  };
});
write('trend.json', trendVectors);

const crossVectors = CROSS_CASES.map((testCase) => {
  const source = SERIES[testCase.series]!;
  const candles = makeCandles(source.closes, source.stepMs);
  return {
    ...testCase,
    expected: findLastCross(
      ema(source.closes, testCase.fastPeriod).values,
      ema(source.closes, testCase.slowPeriod).values,
      candles,
    ),
  };
});
write('cross.json', crossVectors);

const mtfVectors = MTF_CASES.map((testCase) => ({
  ...testCase,
  expected: evaluateMtf(testCase.analyses, testCase.settings),
}));
write('mtf.json', mtfVectors);

write('meta.json', {
  generatedFrom: 'apps/web/src/lib/indicators (TypeScript reference implementation)',
  note: 'Generated once, then frozen. Change the fixtures first, then both implementations. See README.md.',
  counts: {
    series: Object.keys(SERIES).length,
    ema: emaVectors.length,
    trend: trendVectors.length,
    cross: crossVectors.length,
    mtf: mtfVectors.length,
  },
});

console.log(
  `wrote ${Object.keys(SERIES).length} series, ${emaVectors.length} ema, ` +
    `${trendVectors.length} trend, ${crossVectors.length} cross, ${mtfVectors.length} mtf ` +
    `vectors to ${OUT_DIR}`,
);
