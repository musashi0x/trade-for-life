import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  AlertDeduper,
  alertScope,
  dedupKey,
  describeAlert,
  evaluateAlerts,
  type AlertContext,
} from './alertEngine';
import { DEFAULT_SETTINGS } from '@/lib/constants';
import type {
  Alert,
  MtfConfirmation,
  ScannerSettings,
  Timeframe,
  TimeframeAnalysis,
  TrendDirection,
  TrendState,
} from '@/types';

function analysis(overrides: Partial<TimeframeAnalysis> = {}): TimeframeAnalysis {
  return {
    timeframe: '1h',
    state: 'NEUTRAL' as TrendState,
    // Descending by period: an up-ordered ribbon, including the 100/200 pair.
    emaValues: [104, 103, 102, 101, 100],
    alignment: {
      direction: null,
      candlesSinceAlignment: 0,
      alignedSinceCloseTime: null,
      saturated: false,
    },
    crossedOnLastCandle: false,
    emaDistance: 0.01,
    inTouchBand: false,
    lastClose: 105,
    lastCandleOpenTime: 5_000,
    insufficientHistory: false,
    ...overrides,
  };
}

function mtf(direction: TrendDirection, timeframes: Timeframe[]): MtfConfirmation {
  return { direction, timeframes, freshestCandlesSinceAlignment: 1 };
}

function map(...entries: TimeframeAnalysis[]): Partial<Record<Timeframe, TimeframeAnalysis>> {
  return Object.fromEntries(entries.map((a) => [a.timeframe, a]));
}

const settings: ScannerSettings = { ...DEFAULT_SETTINGS };

function context(overrides: Partial<AlertContext> = {}): AlertContext {
  return {
    symbol: 'BTCUSDT',
    previous: {},
    current: {},
    previousMtf: null,
    currentMtf: null,
    isWatched: false,
    settings,
    ...overrides,
  };
}

describe('evaluateAlerts — multi-timeframe trend', () => {
  it('fires when a symbol enters confirmation', () => {
    const alerts = evaluateAlerts(
      context({
        current: map(analysis({ timeframe: '1h' }), analysis({ timeframe: '4h' })),
        currentMtf: mtf('UP', ['1h', '4h']),
      }),
    );

    expect(alerts).toHaveLength(1);
    expect(alerts[0]).toMatchObject({
      type: 'MTF_TREND',
      direction: 'UP',
      symbol: 'BTCUSDT',
      timeframes: ['1h', '4h'],
    });
    expect(alerts[0]!.timeframe).toBeUndefined();
  });

  it('does not fire for a single-timeframe formation', () => {
    // The whole point of the change: one timeframe forming is not a notification.
    const alerts = evaluateAlerts(
      context({
        current: map(analysis({ timeframe: '1h', state: 'FORMING_UP' })),
        currentMtf: null,
      }),
    );

    expect(alerts).toHaveLength(0);
  });

  it('does not re-fire while confirmation continues', () => {
    const alerts = evaluateAlerts(
      context({
        current: map(analysis({ timeframe: '1h' }), analysis({ timeframe: '4h' })),
        previousMtf: mtf('UP', ['1h']),
        currentMtf: mtf('UP', ['1h', '4h']),
      }),
    );

    expect(alerts).toHaveLength(0);
  });

  it('fires again on a direction flip', () => {
    const alerts = evaluateAlerts(
      context({
        current: map(analysis({ timeframe: '1h' }), analysis({ timeframe: '4h' })),
        previousMtf: mtf('UP', ['1h', '4h']),
        currentMtf: mtf('DOWN', ['1h', '4h']),
      }),
    );

    expect(alerts).toHaveLength(1);
    expect(alerts[0]).toMatchObject({ type: 'MTF_TREND', direction: 'DOWN' });
  });

  it('does not fire when confirmation is lost', () => {
    const alerts = evaluateAlerts(
      context({ previousMtf: mtf('UP', ['1h', '4h']), currentMtf: null }),
    );

    expect(alerts).toHaveLength(0);
  });

  it('keys on the newest candle among the confirming timeframes', () => {
    const alerts = evaluateAlerts(
      context({
        current: map(
          analysis({ timeframe: '1h', lastCandleOpenTime: 9_000 }),
          analysis({ timeframe: '4h', lastCandleOpenTime: 4_000 }),
        ),
        currentMtf: mtf('UP', ['1h', '4h']),
      }),
    );

    expect(alerts[0]!.candleOpenTime).toBe(9_000);
  });

  it('respects the watchlist-only scope', () => {
    const scoped = { ...settings, alertsWatchlistOnly: true };
    const analyses = map(analysis({ timeframe: '1h' }), analysis({ timeframe: '4h' }));

    expect(
      evaluateAlerts(
        context({ settings: scoped, current: analyses, currentMtf: mtf('UP', ['1h', '4h']) }),
      ),
    ).toHaveLength(0);

    expect(
      evaluateAlerts(
        context({
          settings: scoped,
          isWatched: true,
          current: analyses,
          currentMtf: mtf('UP', ['1h', '4h']),
        }),
      ).filter((a) => a.type === 'MTF_TREND'),
    ).toHaveLength(1);
  });
});

describe('evaluateAlerts — watchlist crossovers', () => {
  const crossed = (overrides: Partial<TimeframeAnalysis> = {}) =>
    analysis({
      crossedOnLastCandle: true,
      cross: { index: 9, direction: 'UP', candlesSinceCross: 0, crossCloseTime: 5_999 },
      ...overrides,
    });

  it('fires for a watched symbol on a timeframe in the cross set', () => {
    const alerts = evaluateAlerts(
      context({ isWatched: true, current: map(crossed({ timeframe: '1h' })) }),
    );

    expect(alerts).toHaveLength(1);
    expect(alerts[0]).toMatchObject({ type: 'EMA_CROSS', timeframe: '1h', direction: 'UP' });
  });

  it('fires regardless of trend state', () => {
    const alerts = evaluateAlerts(
      context({ isWatched: true, current: map(crossed({ timeframe: '1h', state: 'NEUTRAL' })) }),
    );

    expect(alerts.map((a) => a.type)).toContain('EMA_CROSS');
  });

  it('stays silent on timeframes outside the cross set', () => {
    // 5m and 15m close often enough to flood a 50-symbol watchlist, so they are off by
    // default even though they are enabled and scanned.
    const alerts = evaluateAlerts(
      context({ isWatched: true, current: map(crossed({ timeframe: '5m' })) }),
    );

    expect(alerts).toHaveLength(0);
  });

  it('honours an extended cross set', () => {
    const alerts = evaluateAlerts(
      context({
        isWatched: true,
        settings: { ...settings, crossAlertTimeframes: ['15m', '1h', '4h', '1d'] },
        current: map(crossed({ timeframe: '15m' })),
      }),
    );

    expect(alerts).toHaveLength(1);
  });

  it('never fires on a timeframe that is not enabled', () => {
    const alerts = evaluateAlerts(
      context({
        isWatched: true,
        settings: { ...settings, enabledTimeframes: ['1h', '4h'] },
        current: map(crossed({ timeframe: '1d' })),
      }),
    );

    expect(alerts).toHaveLength(0);
  });

  it('does not fire for an unwatched symbol', () => {
    expect(evaluateAlerts(context({ current: map(crossed({ timeframe: '1h' })) }))).toHaveLength(0);
  });

  it('does not fire while the ordering merely persists', () => {
    const alerts = evaluateAlerts(
      context({
        isWatched: true,
        current: map(
          analysis({
            timeframe: '1h',
            crossedOnLastCandle: false,
            cross: { index: 5, direction: 'UP', candlesSinceCross: 4, crossCloseTime: 1_999 },
          }),
        ),
      }),
    );

    expect(alerts).toHaveLength(0);
  });

  it('raises both alert kinds when a cross and a confirmation land together', () => {
    const alerts = evaluateAlerts(
      context({
        isWatched: true,
        current: map(crossed({ timeframe: '1h' }), analysis({ timeframe: '4h' })),
        currentMtf: mtf('UP', ['1h', '4h']),
      }),
    );

    expect(alerts.map((a) => a.type).sort()).toEqual(['EMA_CROSS', 'MTF_TREND']);
  });

  it('tags a cross that agrees with the long ordering', () => {
    const alerts = evaluateAlerts(
      context({ isWatched: true, current: map(crossed({ timeframe: '1h' })) }),
    );

    expect(alerts[0]!.withStructure).toBe(true);
  });

  it('still delivers a counter-structure cross, flagged', () => {
    // The earliest reversal signal the ribbon gives is counter-structure by definition;
    // suppressing it would make this alert a slower duplicate of MTF_TREND.
    const alerts = evaluateAlerts(
      context({
        isWatched: true,
        current: map(crossed({ timeframe: '1h', emaValues: [104, 103, 102, 100, 101] })),
      }),
    );

    expect(alerts).toHaveLength(1);
    expect(alerts[0]!.withStructure).toBe(false);
  });
});

describe('evaluateAlerts — watchlist touches', () => {
  it('fires when the trigger pair enters the band', () => {
    const alerts = evaluateAlerts(
      context({
        isWatched: true,
        previous: map(analysis({ timeframe: '1h', emaDistance: 0.004 })),
        current: map(analysis({ timeframe: '1h', emaDistance: 0.001 })),
      }),
    );

    expect(alerts).toHaveLength(1);
    expect(alerts[0]).toMatchObject({ type: 'EMA_TOUCH', timeframe: '1h', emaDistance: 0.001 });
  });

  it('does not re-fire while the lines stay in the band', () => {
    const alerts = evaluateAlerts(
      context({
        isWatched: true,
        previous: map(analysis({ timeframe: '1h', emaDistance: 0.001 })),
        current: map(analysis({ timeframe: '1h', emaDistance: 0.0009 })),
      }),
    );

    expect(alerts).toHaveLength(0);
  });

  it('does not fire for an unwatched symbol', () => {
    const alerts = evaluateAlerts(
      context({
        previous: map(analysis({ timeframe: '1h', emaDistance: 0.004 })),
        current: map(analysis({ timeframe: '1h', emaDistance: 0.001 })),
      }),
    );

    expect(alerts).toHaveLength(0);
  });

  it('uses the configured threshold', () => {
    const shared = {
      isWatched: true,
      previous: map(analysis({ timeframe: '1h', emaDistance: 0.05 })),
      current: map(analysis({ timeframe: '1h', emaDistance: 0.015 })),
    };

    expect(evaluateAlerts(context(shared))).toHaveLength(0);
    expect(
      evaluateAlerts(context({ ...shared, settings: { ...settings, touchThreshold: 0.02 } })),
    ).toHaveLength(1);
  });

  it('reports the direction implied by the trigger pair ordering', () => {
    const alerts = evaluateAlerts(
      context({
        isWatched: true,
        previous: map(analysis({ timeframe: '1h', emaDistance: 0.02 })),
        current: map(
          analysis({
            timeframe: '1h',
            emaDistance: 0.0005,
            emaValues: [98, 99, 102, 101, 100],
          }),
        ),
      }),
    );

    expect(alerts[0]!.direction).toBe('DOWN');
  });
});

describe('evaluateAlerts — guards', () => {
  it('ignores timeframes with insufficient history', () => {
    const alerts = evaluateAlerts(
      context({
        isWatched: true,
        current: map(
          analysis({
            timeframe: '1h',
            insufficientHistory: true,
            crossedOnLastCandle: true,
            cross: { index: 9, direction: 'UP', candlesSinceCross: 0, crossCloseTime: 5_999 },
            emaDistance: 0.0001,
          }),
        ),
      }),
    );

    expect(alerts).toHaveLength(0);
  });
});

describe('dedupKey and scope', () => {
  it('scopes single-timeframe alerts to their own timeframe', () => {
    expect(alertScope({ timeframe: '1h' })).toBe('1h');
    expect(dedupKey('BTCUSDT', '1h', 'EMA_CROSS', 5_000)).toBe('BTCUSDT|1h|EMA_CROSS|5000');
  });

  it('gives multi-timeframe alerts one shared slot per symbol', () => {
    expect(alertScope({ timeframe: undefined })).toBe('*');
    expect(dedupKey('BTCUSDT', '*', 'MTF_TREND', 9_000)).toBe('BTCUSDT|*|MTF_TREND|9000');
  });

  it('separates type, scope, symbol and candle', () => {
    expect(dedupKey('BTCUSDT', '1h', 'EMA_TOUCH', 1)).not.toBe(
      dedupKey('BTCUSDT', '1h', 'EMA_CROSS', 1),
    );
    expect(dedupKey('BTCUSDT', '1h', 'EMA_TOUCH', 1)).not.toBe(
      dedupKey('BTCUSDT', '*', 'EMA_TOUCH', 1),
    );
  });
});

describe('AlertDeduper', () => {
  beforeEach(() => vi.useFakeTimers());
  afterEach(() => vi.useRealTimers());

  const candidate = {
    type: 'MTF_TREND' as const,
    symbol: 'BTCUSDT',
    timeframe: undefined,
    candleOpenTime: 1_000,
  };
  const rules = { alertCooldownMs: 60_000, muted: false };

  it('delivers the first alert for a candle and suppresses the second', () => {
    const deduper = new AlertDeduper();

    expect(deduper.decide(candidate, rules)).toEqual({ deliver: true });
    expect(deduper.decide(candidate, rules)).toEqual({ deliver: false, reason: 'duplicate' });
  });

  it('does not dedup a multi-timeframe alert against a later candle set', () => {
    const deduper = new AlertDeduper();
    deduper.decide(candidate, { ...rules, alertCooldownMs: 0 });

    expect(
      deduper.decide({ ...candidate, candleOpenTime: 9_000 }, { ...rules, alertCooldownMs: 0 }),
    ).toEqual({ deliver: true });
  });

  it('keeps the multi slot from colliding with a same-candle cross alert', () => {
    const deduper = new AlertDeduper();
    deduper.decide(candidate, { ...rules, alertCooldownMs: 0 });

    expect(
      deduper.decide(
        { ...candidate, type: 'EMA_CROSS', timeframe: '1h' },
        { ...rules, alertCooldownMs: 0 },
      ),
    ).toEqual({ deliver: true });
  });

  it('suppresses a second symbol alert inside the cooldown', () => {
    const deduper = new AlertDeduper();

    expect(deduper.decide(candidate, rules).deliver).toBe(true);
    expect(deduper.decide({ ...candidate, candleOpenTime: 2_000 }, rules)).toEqual({
      deliver: false,
      reason: 'cooldown',
    });
  });

  it('delivers again once the cooldown expires', () => {
    const deduper = new AlertDeduper();
    deduper.decide(candidate, rules);

    vi.advanceTimersByTime(61_000);

    expect(deduper.decide({ ...candidate, candleOpenTime: 2_000 }, rules).deliver).toBe(true);
  });

  it('does not gate one symbol behind another symbol cooldown', () => {
    const deduper = new AlertDeduper();
    deduper.decide(candidate, rules);

    expect(deduper.decide({ ...candidate, symbol: 'ETHUSDT' }, rules).deliver).toBe(true);
  });

  it('suppresses everything while muted but still records the key', () => {
    const deduper = new AlertDeduper();

    expect(deduper.decide(candidate, { ...rules, muted: true })).toEqual({
      deliver: false,
      reason: 'muted',
    });
    // The same candle must not fire later just because mute was lifted.
    expect(deduper.decide(candidate, rules)).toEqual({ deliver: false, reason: 'duplicate' });
  });

  it('bounds the retained key set', () => {
    const deduper = new AlertDeduper(() => Date.now(), 3);

    for (let i = 0; i < 10; i++) {
      deduper.decide({ ...candidate, candleOpenTime: i }, { alertCooldownMs: 0, muted: false });
    }

    expect(deduper.size).toBe(3);
  });

  it('forgets a symbol removed from the watchlist', () => {
    const deduper = new AlertDeduper();
    deduper.decide(candidate, rules);

    deduper.forget('BTCUSDT');

    expect(deduper.size).toBe(0);
    expect(deduper.decide(candidate, rules).deliver).toBe(true);
  });
});

describe('describeAlert', () => {
  const base: Alert = {
    id: 'a',
    type: 'MTF_TREND',
    symbol: 'BTCUSDT',
    timeframes: ['1h', '4h'],
    direction: 'UP',
    candleOpenTime: 1,
    emaDistance: 0.0012,
    price: 100,
    firedAt: 1,
    suppressed: false,
  };

  it('names every confirming timeframe', () => {
    expect(describeAlert(base)).toBe('BTCUSDT up trend confirmed on 1h + 4h');
  });

  it('orders timeframes shortest first regardless of input order', () => {
    expect(describeAlert({ ...base, timeframes: ['1d', '15m'] })).toContain('15m + 1d');
  });

  it('marks a counter-structure cross', () => {
    expect(
      describeAlert({
        ...base,
        type: 'EMA_CROSS',
        timeframe: '1h',
        timeframes: ['1h'],
        withStructure: false,
      }),
    ).toBe('BTCUSDT EMA cross up on 1h against the 100/200 trend');
  });

  it('leaves an aligned cross unmarked', () => {
    expect(
      describeAlert({
        ...base,
        type: 'EMA_CROSS',
        timeframe: '1h',
        timeframes: ['1h'],
        withStructure: true,
      }),
    ).toBe('BTCUSDT EMA cross up on 1h');
  });

  it('describes a touch with its distance', () => {
    expect(
      describeAlert({ ...base, type: 'EMA_TOUCH', timeframe: '4h', timeframes: ['4h'] }),
    ).toBe('BTCUSDT EMAs converging on 4h (0.12%)');
  });
});
