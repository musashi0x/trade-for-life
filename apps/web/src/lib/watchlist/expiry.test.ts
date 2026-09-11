import { describe, expect, it } from 'vitest';

import { expiringSoon, expiryMapFromRows, noExpiries, remainingLabel } from './expiry';

const now = Date.parse('2026-03-10T12:00:00.000Z');

function at(offsetMs: number): string {
  return new Date(now + offsetMs).toISOString();
}

const HOUR = 60 * 60 * 1000;
const DAY = 24 * HOUR;

describe('expiryMapFromRows', () => {
  it('is empty when there are no rows', () => {
    expect(expiryMapFromRows(undefined)).toBe(noExpiries);
    expect(expiryMapFromRows([])).toBe(noExpiries);
  });

  // Retention off means every row comes back with a null expiry, and the UI reads an empty
  // map as "no countdowns" without needing a separate flag.
  it('leaves out rows the server says never expire', () => {
    const map = expiryMapFromRows([
      { symbol: 'BTCUSDT', telegramDirection: 'BOTH', createdAt: at(-DAY), expiresAt: null },
      { symbol: 'ETHUSDT', telegramDirection: 'BOTH', createdAt: at(-DAY), expiresAt: at(DAY) },
    ]);

    expect(map).not.toHaveProperty('BTCUSDT');
    expect(map.ETHUSDT).toBe(at(DAY));
  });
});

describe('remainingLabel', () => {
  it.each([
    { name: 'days while more than one remains', offset: 6 * DAY + HOUR, want: '6d' },
    { name: 'exactly one day', offset: DAY, want: '1d' },
    { name: 'hours inside the last day', offset: 23 * HOUR, want: '23h' },
    { name: 'exactly one hour', offset: HOUR, want: '1h' },
    { name: 'minutes inside the last hour', offset: 45 * 60 * 1000, want: '45m' },
    // Never "0m": a row with seconds left has not expired, and saying it has would send a
    // user to re-add something that is still there.
    { name: 'at least a minute while any time remains', offset: 5000, want: '1m' },
    { name: 'due at the moment it expires', offset: 0, want: 'due' },
    { name: 'due once the sweep is late', offset: -2 * HOUR, want: 'due' },
  ])('renders $name', ({ offset, want }) => {
    expect(remainingLabel(at(offset), now)).toBe(want);
  });

  it('renders nothing for a timestamp it cannot read', () => {
    expect(remainingLabel('not-a-date', now)).toBe('');
  });
});

describe('expiringSoon', () => {
  it('is true inside the last day and false before it', () => {
    expect(expiringSoon(at(23 * HOUR), now)).toBe(true);
    expect(expiringSoon(at(DAY + 1), now)).toBe(false);
  });

  it('is true for a row already due', () => {
    expect(expiringSoon(at(-HOUR), now)).toBe(true);
  });
});
