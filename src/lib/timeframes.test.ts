import { describe, expect, it } from 'vitest';
import {
  TIMEFRAMES,
  UnsupportedTimeframeError,
  byDurationDesc,
  isTimeframe,
  timeframeDurationMs,
  timeframeMeta,
} from './timeframes';

describe('timeframe registry', () => {
  it('resolves the 4h duration to 14400000 ms', () => {
    expect(timeframeDurationMs('4h')).toBe(14_400_000);
  });

  it('maps every supported timeframe to a TradingView interval', () => {
    expect(TIMEFRAMES.map((tf) => timeframeMeta(tf).tradingViewInterval)).toEqual([
      '5',
      '15',
      '60',
      '240',
      '1D',
    ]);
  });

  it('rejects an unsupported timeframe before any network call', () => {
    expect(() => timeframeMeta('3m')).toThrow(UnsupportedTimeframeError);
    expect(() => timeframeDurationMs('2w')).toThrow(/Unsupported timeframe/);
  });

  it('narrows unknown values', () => {
    expect(isTimeframe('1h')).toBe(true);
    expect(isTimeframe('1w')).toBe(false);
    expect(isTimeframe(60)).toBe(false);
  });

  it('sorts longest timeframe first', () => {
    expect([...TIMEFRAMES].sort(byDurationDesc)).toEqual(['1d', '4h', '1h', '15m', '5m']);
  });
});
