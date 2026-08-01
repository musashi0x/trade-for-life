import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { AlertDeduper, dedupKey, describeAlert, evaluateAlerts } from './alertEngine';
import { DEFAULT_SETTINGS } from '@/lib/constants';
import type { Alert, ScannerSettings, TimeframeAnalysis, TrendState } from '@/types';

function analysis(overrides: Partial<TimeframeAnalysis> = {}): TimeframeAnalysis {
  return {
    timeframe: '1h',
    state: 'NEUTRAL' as TrendState,
    fastEma: 100,
    slowEma: 99,
    emaDistance: 0.01,
    inTouchBand: false,
    lastClose: 101,
    lastCandleOpenTime: 5_000,
    insufficientHistory: false,
    ...overrides,
  };
}

const settings: ScannerSettings = { ...DEFAULT_SETTINGS };

describe('evaluateAlerts — trend formation', () => {
  it('fires when a symbol enters a forming state', () => {
    const alerts = evaluateAlerts({
      symbol: 'BTCUSDT',
      timeframe: '1h',
      previous: analysis({ state: 'NEUTRAL' }),
      current: analysis({ state: 'FORMING_UP' }),
      isWatched: false,
      settings,
    });

    expect(alerts).toHaveLength(1);
    expect(alerts[0]).toMatchObject({ type: 'TREND_FORMATION', direction: 'UP', symbol: 'BTCUSDT' });
  });

  it('does not re-fire while the state is unchanged', () => {
    const alerts = evaluateAlerts({
      symbol: 'BTCUSDT',
      timeframe: '1h',
      previous: analysis({ state: 'FORMING_UP' }),
      current: analysis({ state: 'FORMING_UP' }),
      isWatched: false,
      settings,
    });

    expect(alerts).toHaveLength(0);
  });

  it('fires on a direction flip', () => {
    const alerts = evaluateAlerts({
      symbol: 'BTCUSDT',
      timeframe: '1h',
      previous: analysis({ state: 'FORMING_UP' }),
      current: analysis({ state: 'FORMING_DOWN', fastEma: 98, slowEma: 99, lastClose: 97 }),
      isWatched: false,
      settings,
    });

    expect(alerts[0]).toMatchObject({ type: 'TREND_FORMATION', direction: 'DOWN' });
  });

  it('honours the watchlist-only scope', () => {
    const scoped = { ...settings, alertsWatchlistOnly: true };

    expect(
      evaluateAlerts({
        symbol: 'BTCUSDT',
        timeframe: '1h',
        previous: analysis(),
        current: analysis({ state: 'FORMING_UP' }),
        isWatched: false,
        settings: scoped,
      }),
    ).toHaveLength(0);

    expect(
      evaluateAlerts({
        symbol: 'BTCUSDT',
        timeframe: '1h',
        previous: analysis(),
        current: analysis({ state: 'FORMING_UP' }),
        isWatched: true,
        settings: scoped,
      }).some((a) => a.type === 'TREND_FORMATION'),
    ).toBe(true);
  });

  it('stays silent on insufficient history', () => {
    expect(
      evaluateAlerts({
        symbol: 'BTCUSDT',
        timeframe: '1h',
        current: analysis({ state: 'FORMING_UP', insufficientHistory: true }),
        isWatched: true,
        settings,
      }),
    ).toHaveLength(0);
  });

  it('stays silent for established and neutral states', () => {
    for (const state of ['ESTABLISHED_UP', 'ESTABLISHED_DOWN', 'NEUTRAL'] as TrendState[]) {
      expect(
        evaluateAlerts({
          symbol: 'BTCUSDT',
          timeframe: '1h',
          previous: analysis(),
          current: analysis({ state }),
          isWatched: true,
          settings,
        }).filter((a) => a.type === 'TREND_FORMATION'),
      ).toHaveLength(0);
    }
  });
});

describe('evaluateAlerts — EMA touch', () => {
  it('fires for a watched symbol entering the band', () => {
    const alerts = evaluateAlerts({
      symbol: 'BTCUSDT',
      timeframe: '4h',
      previous: analysis({ emaDistance: 0.004 }),
      current: analysis({ emaDistance: 0.001 }),
      isWatched: true,
      settings,
    });

    expect(alerts.filter((a) => a.type === 'EMA_TOUCH')).toHaveLength(1);
    expect(alerts[0]!.emaDistance).toBe(0.001);
  });

  it('does not re-fire while the lines stay inside the band', () => {
    const alerts = evaluateAlerts({
      symbol: 'BTCUSDT',
      timeframe: '4h',
      previous: analysis({ emaDistance: 0.0009 }),
      current: analysis({ emaDistance: 0.0008 }),
      isWatched: true,
      settings,
    });

    expect(alerts.filter((a) => a.type === 'EMA_TOUCH')).toHaveLength(0);
  });

  it('never fires for a symbol that is not watched', () => {
    const alerts = evaluateAlerts({
      symbol: 'BTCUSDT',
      timeframe: '4h',
      previous: analysis({ emaDistance: 0.004 }),
      current: analysis({ emaDistance: 0.0001 }),
      isWatched: false,
      settings,
    });

    expect(alerts.filter((a) => a.type === 'EMA_TOUCH')).toHaveLength(0);
  });

  it('respects a changed threshold', () => {
    const context = {
      symbol: 'BTCUSDT',
      timeframe: '4h' as const,
      previous: analysis({ emaDistance: 0.02 }),
      current: analysis({ emaDistance: 0.005 }),
      isWatched: true,
    };

    expect(evaluateAlerts({ ...context, settings }).filter((a) => a.type === 'EMA_TOUCH')).toHaveLength(
      0,
    );
    expect(
      evaluateAlerts({ ...context, settings: { ...settings, touchThreshold: 0.01 } }).filter(
        (a) => a.type === 'EMA_TOUCH',
      ),
    ).toHaveLength(1);
  });

  it('reports the direction implied by the EMA ordering', () => {
    const alerts = evaluateAlerts({
      symbol: 'BTCUSDT',
      timeframe: '4h',
      previous: analysis({ emaDistance: 0.02 }),
      current: analysis({ emaDistance: 0.0005, fastEma: 98, slowEma: 99 }),
      isWatched: true,
      settings,
    });

    expect(alerts.find((a) => a.type === 'EMA_TOUCH')!.direction).toBe('DOWN');
  });
});

describe('AlertDeduper', () => {
  beforeEach(() => vi.useFakeTimers());
  afterEach(() => vi.useRealTimers());

  const candidate = {
    type: 'TREND_FORMATION' as const,
    symbol: 'BTCUSDT',
    timeframe: '1h' as const,
    candleOpenTime: 1_000,
  };
  const rules = { alertCooldownMs: 60_000, muted: false };

  it('delivers the first alert for a candle and suppresses the second', () => {
    const deduper = new AlertDeduper();

    expect(deduper.decide(candidate, rules)).toEqual({ deliver: true });
    expect(deduper.decide(candidate, rules)).toEqual({ deliver: false, reason: 'duplicate' });
  });

  it('suppresses a second symbol alert inside the cooldown', () => {
    const deduper = new AlertDeduper();

    expect(deduper.decide(candidate, rules).deliver).toBe(true);
    expect(
      deduper.decide({ ...candidate, timeframe: '4h', candleOpenTime: 2_000 }, rules),
    ).toEqual({ deliver: false, reason: 'cooldown' });
  });

  it('delivers again once the cooldown expires', () => {
    const deduper = new AlertDeduper();
    deduper.decide(candidate, rules);

    vi.advanceTimersByTime(61_000);

    expect(
      deduper.decide({ ...candidate, candleOpenTime: 2_000 }, rules).deliver,
    ).toBe(true);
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

describe('dedupKey', () => {
  it('separates type, timeframe, symbol and candle', () => {
    expect(dedupKey('BTCUSDT', '1h', 'EMA_TOUCH', 1)).toBe('BTCUSDT|1h|EMA_TOUCH|1');
    expect(dedupKey('BTCUSDT', '1h', 'EMA_TOUCH', 1)).not.toBe(
      dedupKey('BTCUSDT', '1h', 'TREND_FORMATION', 1),
    );
  });
});

describe('describeAlert', () => {
  const base: Alert = {
    id: 'a',
    type: 'TREND_FORMATION',
    symbol: 'BTCUSDT',
    timeframe: '4h',
    direction: 'UP',
    candleOpenTime: 1,
    emaDistance: 0.0012,
    price: 100,
    firedAt: 1,
    suppressed: false,
  };

  it('describes a formation', () => {
    expect(describeAlert(base)).toBe('BTCUSDT forming up trend on 4h');
  });

  it('describes a touch with its distance', () => {
    expect(describeAlert({ ...base, type: 'EMA_TOUCH' })).toBe(
      'BTCUSDT EMAs converging on 4h (0.12%)',
    );
  });
});
