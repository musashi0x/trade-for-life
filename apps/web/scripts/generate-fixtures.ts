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
import {
  buildScanResult,
  hasFormingTimeframe,
  isAllInsufficientHistory,
  sortResults,
  type SortKey,
} from '../src/lib/scanner/results';
import type {
  MtfConfirmation,
  SymbolInfo,
  Timeframe,
  TimeframeAnalysis,
  TrendDirection,
  TrendState,
} from '@/types';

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
 * Analyses feeding the screener-row vectors.
 *
 * Only the fields the row assembly and the sort actually read are varied; everything else
 * is held constant so a vector diff points straight at what changed.
 */
function screenerAnalysis(
  timeframe: Timeframe,
  state: TrendState,
  since: number,
  options: { insufficient?: boolean } = {},
): TimeframeAnalysis {
  const insufficient = options.insufficient ?? false;
  const direction: TrendDirection | null =
    state === 'NEUTRAL' ? null : state.endsWith('UP') ? 'UP' : 'DOWN';

  return {
    timeframe,
    state,
    emaValues: insufficient ? [] : [104, 103, 102, 101, 100],
    alignment: {
      direction,
      candlesSinceAlignment: since,
      alignedSinceCloseTime: direction === null ? null : 1_000,
      saturated: false,
    },
    crossedOnLastCandle: false,
    // An unclassifiable timeframe reports Infinity rather than zero, and zero would read as
    // "touching". This is the field the sentinel-string encoding below exists for.
    emaDistance: insufficient ? Number.POSITIVE_INFINITY : 0.01,
    inTouchBand: false,
    lastClose: 101,
    lastCandleOpenTime: 500,
    insufficientHistory: insufficient,
  };
}

function symbolInfo(
  symbol: string,
  quoteVolume24h = 1_000_000,
  priceChangePercent24h = 1.5,
): SymbolInfo {
  return {
    symbol,
    baseAsset: symbol.replace('USDT', ''),
    quoteAsset: 'USDT',
    quoteVolume24h,
    lastPrice: 100,
    priceChangePercent24h,
  };
}

/** The arguments of one `buildScanResult` call. */
interface ScreenerRowInput {
  info: SymbolInfo;
  analyses: Partial<Record<Timeframe, TimeframeAnalysis>>;
  updatedAt: number;
  mtf: MtfConfirmation | null;
}

function rowInput(
  info: SymbolInfo,
  analyses: TimeframeAnalysis[],
  mtf: MtfConfirmation | null = null,
): ScreenerRowInput {
  return { info, analyses: byTimeframe(...analyses), updatedAt: 1_700_000_000_000, mtf };
}

/**
 * Row-assembly cases. The two things a divergence would hide are the ordering of
 * `formingTimeframes` and whether a row appears at all, so the no-history and
 * nothing-forming shapes are pinned alongside the ordering ones.
 */
const SCREENER_ROW_CASES: { name: string; description: string; input: ScreenerRowInput }[] = [
  {
    name: 'ordered_freshest_alignment_first',
    description: 'Three forming timeframes with distinct ages: freshest leads, 4h trails.',
    input: rowInput(symbolInfo('BTCUSDT'), [
      screenerAnalysis('5m', 'FORMING_UP', 4),
      screenerAnalysis('1h', 'FORMING_UP', 1),
      screenerAnalysis('4h', 'FORMING_UP', 9),
    ]),
  },
  {
    name: 'equal_freshness_prefers_the_longer_timeframe',
    description: 'Identical alignment ages, so the whole order is decided by the tie-break.',
    input: rowInput(symbolInfo('ETHUSDT'), [
      screenerAnalysis('5m', 'FORMING_UP', 2),
      screenerAnalysis('15m', 'FORMING_UP', 2),
      screenerAnalysis('1d', 'FORMING_UP', 2),
    ]),
  },
  {
    name: 'directions_mix_on_one_row',
    description: 'A down formation and an up formation share a row; freshness still decides.',
    input: rowInput(symbolInfo('SOLUSDT'), [
      screenerAnalysis('15m', 'FORMING_DOWN', 1),
      screenerAnalysis('4h', 'FORMING_UP', 3),
    ]),
  },
  {
    name: 'non_forming_states_are_excluded',
    description: 'Established and neutral timeframes are not formations and must not be listed.',
    input: rowInput(symbolInfo('ADAUSDT'), [
      screenerAnalysis('5m', 'ESTABLISHED_UP', 40),
      screenerAnalysis('1h', 'NEUTRAL', 0),
      screenerAnalysis('4h', 'FORMING_DOWN', 3),
    ]),
  },
  {
    name: 'nothing_forming',
    description: 'An established-only row: no formations, so the sort key has nothing to read.',
    input: rowInput(symbolInfo('XRPUSDT'), [screenerAnalysis('1h', 'ESTABLISHED_UP', 40)]),
  },
  {
    name: 'all_insufficient_history',
    description:
      'Every timeframe too short to classify. Each carries an Infinity emaDistance, which is ' +
      'the field a naive JSON round trip turns into a silent zero.',
    input: rowInput(symbolInfo('NEWUSDT'), [
      screenerAnalysis('1h', 'NEUTRAL', 0, { insufficient: true }),
      screenerAnalysis('4h', 'NEUTRAL', 0, { insufficient: true }),
    ]),
  },
  {
    name: 'partially_insufficient_history',
    description: 'One timeframe lacks history, another is forming: the row is still classifiable.',
    input: rowInput(symbolInfo('DOGEUSDT'), [
      screenerAnalysis('1h', 'NEUTRAL', 0, { insufficient: true }),
      screenerAnalysis('4h', 'FORMING_UP', 2),
    ]),
  },
  {
    name: 'no_analyses_at_all',
    description:
      'A symbol whose candles have not been fetched yet. Nothing to judge, so it is not ' +
      'all-insufficient either.',
    input: rowInput(symbolInfo('EMPTYUSDT'), []),
  },
  {
    name: 'confirmed_row_carries_its_mtf',
    description: 'A multi-timeframe confirmation rides along without touching the ordering.',
    input: rowInput(
      symbolInfo('LINKUSDT'),
      [screenerAnalysis('1h', 'FORMING_UP', 1), screenerAnalysis('4h', 'ESTABLISHED_UP', 20)],
      { direction: 'UP', timeframes: ['1h', '4h'], freshestCandlesSinceAlignment: 1 },
    ),
  },
];

/**
 * Sort cases. The stability entries are the ones worth the file space: when every key ties,
 * both implementations must fall back to input order, and a comparator that is merely
 * "close enough" reshuffles a user's screener depending on which side rendered it.
 */
const SCREENER_SORT_CASES: {
  name: string;
  description: string;
  key: SortKey;
  rows: ScreenerRowInput[];
}[] = [
  {
    name: 'recency_puts_nothing_forming_last',
    description: 'A row with no formation sorts behind every row that has one.',
    key: 'recency',
    rows: [
      rowInput(symbolInfo('CCCUSDT', 10), [screenerAnalysis('1h', 'ESTABLISHED_UP', 40)]),
      rowInput(symbolInfo('AAAUSDT', 10), [screenerAnalysis('1h', 'FORMING_UP', 5)]),
      rowInput(symbolInfo('BBBUSDT', 10), [screenerAnalysis('1h', 'FORMING_UP', 1)]),
    ],
  },
  {
    name: 'recency_breaks_ties_on_volume',
    description: 'Equal freshness resolves to the more liquid pair.',
    key: 'recency',
    rows: [
      rowInput(symbolInfo('LOWUSDT', 1), [screenerAnalysis('1h', 'FORMING_UP', 2)]),
      rowInput(symbolInfo('HIGHUSDT', 999), [screenerAnalysis('1h', 'FORMING_UP', 2)]),
    ],
  },
  {
    name: 'recency_ties_on_both_keys_keep_input_order',
    description:
      'Equal freshness and equal volume: the comparator is exhausted, so only a stable sort ' +
      'gives the same answer twice.',
    key: 'recency',
    rows: [
      rowInput(symbolInfo('ZZZUSDT', 500), [screenerAnalysis('1h', 'FORMING_UP', 2)]),
      rowInput(symbolInfo('AAAUSDT', 500), [screenerAnalysis('1h', 'FORMING_UP', 2)]),
      rowInput(symbolInfo('MMMUSDT', 500), [screenerAnalysis('1h', 'FORMING_UP', 2)]),
    ],
  },
  {
    name: 'recency_with_nothing_forming_anywhere_falls_back_to_volume',
    description:
      'No row has a formation, so both sides substitute their own "missing" sentinel and the ' +
      'volume tie-break decides. A mismatched sentinel would surface here.',
    key: 'recency',
    rows: [
      rowInput(symbolInfo('SMALLUSDT', 5), [screenerAnalysis('1h', 'ESTABLISHED_UP', 40)]),
      rowInput(symbolInfo('BIGUSDT', 700), [screenerAnalysis('1h', 'NEUTRAL', 0)]),
      rowInput(symbolInfo('MIDUSDT', 90), [screenerAnalysis('4h', 'ESTABLISHED_DOWN', 12)]),
    ],
  },
  {
    name: 'volume_is_descending',
    description: 'Volume ordering ignores freshness entirely.',
    key: 'volume',
    rows: [
      rowInput(symbolInfo('AAAUSDT', 100), [screenerAnalysis('1h', 'FORMING_UP', 1)]),
      rowInput(symbolInfo('BBBUSDT', 900), [screenerAnalysis('1h', 'FORMING_UP', 5)]),
      rowInput(symbolInfo('CCCUSDT', 500), [screenerAnalysis('1h', 'FORMING_UP', 3)]),
    ],
  },
  {
    name: 'volume_ties_keep_input_order',
    description: 'Volume has no secondary key, so equal volumes must not be reordered.',
    key: 'volume',
    rows: [
      rowInput(symbolInfo('ZZZUSDT', 42), [screenerAnalysis('1h', 'FORMING_UP', 9)]),
      rowInput(symbolInfo('AAAUSDT', 42), [screenerAnalysis('1h', 'FORMING_UP', 1)]),
    ],
  },
  {
    name: 'change_is_descending_including_negatives',
    description: 'Percent change sorts high to low, with losers below zero.',
    key: 'change',
    rows: [
      rowInput(symbolInfo('FLATUSDT', 10, 0), [screenerAnalysis('1h', 'FORMING_UP', 1)]),
      rowInput(symbolInfo('DOWNUSDT', 10, -7.25), [screenerAnalysis('1h', 'FORMING_DOWN', 1)]),
      rowInput(symbolInfo('UPUSDT', 10, 12.5), [screenerAnalysis('1h', 'FORMING_UP', 1)]),
    ],
  },
  {
    name: 'change_ties_keep_input_order',
    description: 'Percent change has no secondary key either.',
    key: 'change',
    rows: [
      rowInput(symbolInfo('ZZZUSDT', 1, 3.5), [screenerAnalysis('1h', 'FORMING_UP', 1)]),
      rowInput(symbolInfo('AAAUSDT', 900, 3.5), [screenerAnalysis('1h', 'FORMING_UP', 1)]),
    ],
  },
  {
    name: 'insufficient_history_rows_still_sort',
    description:
      'Rows whose every timeframe lacks history carry an Infinity emaDistance through the ' +
      'sort. They have no formation, so they trail behind the one row that does.',
    key: 'recency',
    rows: [
      rowInput(symbolInfo('NEWAUSDT', 3), [
        screenerAnalysis('1h', 'NEUTRAL', 0, { insufficient: true }),
      ]),
      rowInput(symbolInfo('LIVEUSDT', 2), [screenerAnalysis('1h', 'FORMING_UP', 6)]),
      rowInput(symbolInfo('NEWBUSDT', 8), [
        screenerAnalysis('4h', 'NEUTRAL', 0, { insufficient: true }),
      ]),
    ],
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

const screenerRowVectors = SCREENER_ROW_CASES.map(({ name, description, input }) => {
  const row = buildScanResult(input.info, input.analyses, input.updatedAt, input.mtf);
  return {
    name,
    description,
    ...input,
    expected: {
      formingTimeframes: row.formingTimeframes,
      freshestCandlesSinceAlignment: row.freshestCandlesSinceAlignment,
      hasFormingTimeframe: hasFormingTimeframe(row),
      allInsufficientHistory: isAllInsufficientHistory(input.analyses),
    },
  };
});

const screenerSortVectors = SCREENER_SORT_CASES.map((testCase) => ({
  ...testCase,
  expected: sortResults(
    testCase.rows.map((row) => buildScanResult(row.info, row.analyses, row.updatedAt, row.mtf)),
    testCase.key,
  ).map((row) => row.symbol),
}));

write('screener.json', { rows: screenerRowVectors, sorts: screenerSortVectors });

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
  // Kept beside `counts` rather than inside it: the indicator suites assert on `counts`
  // exactly, and the screener vectors are a separate gate over a separate package.
  screener: { rows: screenerRowVectors.length, sorts: screenerSortVectors.length },
});

console.log(
  `wrote ${Object.keys(SERIES).length} series, ${emaVectors.length} ema, ` +
    `${trendVectors.length} trend, ${crossVectors.length} cross, ${mtfVectors.length} mtf, ` +
    `${screenerRowVectors.length} screener-row, ${screenerSortVectors.length} screener-sort ` +
    `vectors to ${OUT_DIR}`,
);
