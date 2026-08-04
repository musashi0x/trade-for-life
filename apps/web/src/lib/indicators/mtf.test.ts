import { describe, expect, it } from 'vitest';
import type { Timeframe, TimeframeAnalysis, TrendDirection, TrendState } from '@/types';
import {
  clampMinAlignedTimeframes,
  effectiveAnchor,
  evaluateMtf,
  isAlertingTransition,
  mtfTransition,
  type MtfSettings,
} from './mtf';

const ALL: Timeframe[] = ['5m', '15m', '1h', '4h', '1d'];

const SETTINGS: MtfSettings = {
  enabledTimeframes: ALL,
  minAlignedTimeframes: 2,
  anchorTimeframe: '1h',
};

/** Builds just enough of an analysis for the confirmation rules to read. */
function analysis(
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

function analyses(
  ...entries: TimeframeAnalysis[]
): Partial<Record<Timeframe, TimeframeAnalysis>> {
  return Object.fromEntries(entries.map((a) => [a.timeframe, a]));
}

describe('evaluateMtf', () => {
  it('confirms two aligned timeframes when one is forming', () => {
    const result = evaluateMtf(
      analyses(analysis('1h', 'FORMING_UP'), analysis('4h', 'ESTABLISHED_UP')),
      SETTINGS,
    );

    expect(result).toMatchObject({ direction: 'UP', timeframes: ['1h', '4h'] });
  });

  it('does not confirm a single aligned timeframe', () => {
    expect(evaluateMtf(analyses(analysis('1h', 'FORMING_UP')), SETTINGS)).toBeNull();
  });

  it('does not confirm when no member is freshly formed', () => {
    // Aligned for weeks is a standing state, not an event worth notifying about.
    const result = evaluateMtf(
      analyses(
        analysis('1h', 'ESTABLISHED_UP'),
        analysis('4h', 'ESTABLISHED_UP'),
        analysis('1d', 'ESTABLISHED_UP'),
      ),
      SETTINGS,
    );

    expect(result).toBeNull();
  });

  it('does not let opposing directions sum', () => {
    const result = evaluateMtf(
      analyses(analysis('15m', 'FORMING_UP'), analysis('4h', 'FORMING_DOWN')),
      SETTINGS,
    );

    expect(result).toBeNull();
  });

  it('excludes timeframes flagged as insufficient history', () => {
    const result = evaluateMtf(
      analyses(
        analysis('1h', 'FORMING_UP'),
        analysis('1d', 'ESTABLISHED_UP', { insufficient: true }),
      ),
      SETTINGS,
    );

    expect(result).toBeNull();
  });

  it('excludes NEUTRAL timeframes', () => {
    const result = evaluateMtf(
      analyses(analysis('1h', 'FORMING_UP'), analysis('4h', 'NEUTRAL')),
      SETTINGS,
    );

    expect(result).toBeNull();
  });

  it('resolves both directions qualifying by breadth, then freshness', () => {
    const result = evaluateMtf(
      analyses(
        analysis('5m', 'FORMING_DOWN'),
        analysis('15m', 'ESTABLISHED_DOWN'),
        analysis('1h', 'ESTABLISHED_DOWN'),
        analysis('4h', 'FORMING_UP'),
        analysis('1d', 'ESTABLISHED_UP'),
      ),
      SETTINGS,
    );

    expect(result?.direction).toBe('DOWN');
    expect(result?.timeframes).toEqual(['5m', '15m', '1h']);
  });

  it('reports the freshest alignment among its confirming timeframes', () => {
    const result = evaluateMtf(
      analyses(
        analysis('1h', 'FORMING_UP', { since: 3 }),
        analysis('4h', 'ESTABLISHED_UP', { since: 11 }),
      ),
      SETTINGS,
    );

    expect(result?.freshestCandlesSinceAlignment).toBe(3);
  });

  it('orders confirming timeframes shortest first', () => {
    const result = evaluateMtf(
      analyses(
        analysis('4h', 'ESTABLISHED_UP'),
        analysis('15m', 'FORMING_UP'),
        analysis('1h', 'ESTABLISHED_UP'),
      ),
      SETTINGS,
    );

    expect(result?.timeframes).toEqual(['15m', '1h', '4h']);
  });

  it('respects a raised threshold', () => {
    const result = evaluateMtf(
      analyses(analysis('1h', 'FORMING_UP'), analysis('4h', 'ESTABLISHED_UP')),
      { ...SETTINGS, minAlignedTimeframes: 3 },
    );

    expect(result).toBeNull();
  });

  it('is pure: identical input yields identical output', () => {
    const input = analyses(analysis('1h', 'FORMING_UP'), analysis('4h', 'ESTABLISHED_UP'));
    expect(evaluateMtf(input, SETTINGS)).toEqual(evaluateMtf(input, SETTINGS));
  });
});

describe('the anchor rule', () => {
  it('rejects two correlated intraday timeframes', () => {
    // One one-hour impulse aligns both, so counting them as two agreements is counting
    // the same move twice — the precise noise the anchor exists to remove.
    const result = evaluateMtf(
      analyses(analysis('5m', 'FORMING_UP'), analysis('15m', 'FORMING_UP')),
      SETTINGS,
    );

    expect(result).toBeNull();
  });

  it('confirms the two highest timeframes on their own', () => {
    const result = evaluateMtf(
      analyses(analysis('4h', 'FORMING_UP'), analysis('1d', 'ESTABLISHED_UP')),
      SETTINGS,
    );

    expect(result).toMatchObject({ direction: 'UP', timeframes: ['4h', '1d'] });
  });

  it('lets short timeframes count once the anchor is present', () => {
    const result = evaluateMtf(
      analyses(
        analysis('5m', 'FORMING_UP'),
        analysis('15m', 'FORMING_UP'),
        analysis('1h', 'FORMING_UP'),
      ),
      SETTINGS,
    );

    expect(result?.timeframes).toEqual(['5m', '15m', '1h']);
  });

  it('honours a lowered anchor', () => {
    const result = evaluateMtf(
      analyses(analysis('5m', 'FORMING_UP'), analysis('15m', 'FORMING_UP')),
      { ...SETTINGS, anchorTimeframe: '5m' },
    );

    expect(result?.timeframes).toEqual(['5m', '15m']);
  });

  it('falls back to the longest enabled timeframe when the anchor is unreachable', () => {
    // Anchor 4h with only 5m/15m/1h enabled must not make confirmation impossible.
    const settings: MtfSettings = {
      enabledTimeframes: ['5m', '15m', '1h'],
      minAlignedTimeframes: 2,
      anchorTimeframe: '4h',
    };

    expect(effectiveAnchor(settings)).toBe('1h');
    expect(
      evaluateMtf(analyses(analysis('15m', 'FORMING_UP'), analysis('1h', 'FORMING_UP')), settings),
    ).toMatchObject({ timeframes: ['15m', '1h'] });
  });

  it('still rejects a set that misses the fallback anchor', () => {
    const settings: MtfSettings = {
      enabledTimeframes: ['5m', '15m', '1h'],
      minAlignedTimeframes: 2,
      anchorTimeframe: '4h',
    };

    expect(
      evaluateMtf(analyses(analysis('5m', 'FORMING_UP'), analysis('15m', 'FORMING_UP')), settings),
    ).toBeNull();
  });

  it('returns null when nothing is enabled', () => {
    expect(effectiveAnchor({ ...SETTINGS, enabledTimeframes: [] })).toBeUndefined();
    expect(evaluateMtf(analyses(analysis('1h', 'FORMING_UP')), { ...SETTINGS, enabledTimeframes: [] })).toBeNull();
  });
});

describe('mtfTransition', () => {
  const up = { direction: 'UP' as const, timeframes: ['1h' as Timeframe], freshestCandlesSinceAlignment: 1 };
  const down = { direction: 'DOWN' as const, timeframes: ['1h' as Timeframe], freshestCandlesSinceAlignment: 1 };
  const widerUp = {
    direction: 'UP' as const,
    timeframes: ['1h', '4h'] as Timeframe[],
    freshestCandlesSinceAlignment: 0,
  };

  it('reports entry from nothing', () => {
    expect(mtfTransition(null, up)).toBe('entered');
  });

  it('reports continuation even as the confirming set grows', () => {
    expect(mtfTransition(up, widerUp)).toBe('continuing');
  });

  it('reports a direction flip', () => {
    expect(mtfTransition(up, down)).toBe('flipped');
  });

  it('reports a lost confirmation', () => {
    expect(mtfTransition(up, null)).toBe('lost');
  });

  it('reports nothing when there was never a confirmation', () => {
    expect(mtfTransition(null, null)).toBe('none');
  });

  it('alerts only on entry and flip', () => {
    expect(isAlertingTransition('entered')).toBe(true);
    expect(isAlertingTransition('flipped')).toBe(true);
    expect(isAlertingTransition('continuing')).toBe(false);
    expect(isAlertingTransition('lost')).toBe(false);
    expect(isAlertingTransition('none')).toBe(false);
  });
});

describe('clampMinAlignedTimeframes', () => {
  it('keeps a value the enabled set can satisfy', () => {
    expect(clampMinAlignedTimeframes(3, 5)).toBe(3);
  });

  it('clamps above the enabled count', () => {
    expect(clampMinAlignedTimeframes(9, 5)).toBe(5);
  });

  it('clamps below one, so single-timeframe alerting stays reachable', () => {
    expect(clampMinAlignedTimeframes(0, 5)).toBe(1);
    expect(clampMinAlignedTimeframes(1, 5)).toBe(1);
  });

  it('rejects a non-integer', () => {
    expect(clampMinAlignedTimeframes(2.5, 5)).toBe(1);
  });
});
