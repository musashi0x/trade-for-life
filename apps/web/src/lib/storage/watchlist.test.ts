import { describe, expect, it } from 'vitest';
import { addSymbol, isWatched, removeSymbol, toggleSymbol } from './watchlist';

describe('addSymbol', () => {
  it('appends a normalized symbol', () => {
    const outcome = addSymbol(['BTCUSDT'], ' ethusdt ');
    expect(outcome.ok && outcome.symbols).toEqual(['BTCUSDT', 'ETHUSDT']);
    expect(outcome.ok && outcome.changed).toBe(true);
  });

  it('treats a duplicate add as a no-op', () => {
    const outcome = addSymbol(['BTCUSDT'], 'btcusdt');
    expect(outcome.ok).toBe(true);
    expect(outcome.symbols).toEqual(['BTCUSDT']);
    expect(outcome.ok && outcome.changed).toBe(false);
  });

  it('refuses to exceed the cap and explains why', () => {
    const full = Array.from({ length: 3 }, (_, i) => `SYM${i}USDT`);
    const outcome = addSymbol(full, 'NEWUSDT', 3);

    expect(outcome.ok).toBe(false);
    expect(outcome.symbols).toEqual(full);
    expect(outcome.ok === false && outcome.message).toMatch(/limited to 3/);
  });

  it('rejects an empty symbol', () => {
    expect(addSymbol([], '   ').ok).toBe(false);
  });

  it('does not mutate the input list', () => {
    const original = ['BTCUSDT'];
    addSymbol(original, 'ETHUSDT');
    expect(original).toEqual(['BTCUSDT']);
  });
});

describe('removeSymbol', () => {
  it('removes a symbol regardless of case', () => {
    const outcome = removeSymbol(['BTCUSDT', 'ETHUSDT'], 'btcusdt');
    expect(outcome.symbols).toEqual(['ETHUSDT']);
    expect(outcome.ok && outcome.changed).toBe(true);
  });

  it('reports no change when the symbol is absent', () => {
    const outcome = removeSymbol(['BTCUSDT'], 'SOLUSDT');
    expect(outcome.ok && outcome.changed).toBe(false);
  });
});

describe('toggleSymbol', () => {
  it('adds when absent and removes when present', () => {
    const added = toggleSymbol([], 'BTCUSDT');
    expect(added.symbols).toEqual(['BTCUSDT']);

    const removed = toggleSymbol(added.symbols, 'BTCUSDT');
    expect(removed.symbols).toEqual([]);
  });

  it('surfaces the cap refusal when toggling on a full list', () => {
    const outcome = toggleSymbol(['A', 'B'], 'C', 2);
    expect(outcome.ok).toBe(false);
  });
});

describe('isWatched', () => {
  it('matches case-insensitively', () => {
    expect(isWatched(['BTCUSDT'], 'btcusdt')).toBe(true);
    expect(isWatched(['BTCUSDT'], 'ETHUSDT')).toBe(false);
  });
});
