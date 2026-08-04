import { WATCHLIST_MAX_SYMBOLS } from '@/lib/constants';

export type MutationOutcome =
  | { ok: true; symbols: string[]; changed: boolean }
  | { ok: false; symbols: string[]; message: string };

export function addSymbol(
  symbols: readonly string[],
  symbol: string,
  max = WATCHLIST_MAX_SYMBOLS,
): MutationOutcome {
  const normalized = symbol.trim().toUpperCase();
  if (normalized.length === 0) {
    return { ok: false, symbols: [...symbols], message: 'Symbol cannot be empty.' };
  }

  // A duplicate add is a no-op rather than an error: the user's intent is already met.
  if (symbols.includes(normalized)) {
    return { ok: true, symbols: [...symbols], changed: false };
  }

  if (symbols.length >= max) {
    return {
      ok: false,
      symbols: [...symbols],
      message: `Watchlist is limited to ${max} symbols. Remove one before adding another.`,
    };
  }

  return { ok: true, symbols: [...symbols, normalized], changed: true };
}

export function removeSymbol(symbols: readonly string[], symbol: string): MutationOutcome {
  const normalized = symbol.trim().toUpperCase();
  const next = symbols.filter((s) => s !== normalized);
  return { ok: true, symbols: next, changed: next.length !== symbols.length };
}

export function toggleSymbol(
  symbols: readonly string[],
  symbol: string,
  max = WATCHLIST_MAX_SYMBOLS,
): MutationOutcome {
  const normalized = symbol.trim().toUpperCase();
  return symbols.includes(normalized)
    ? removeSymbol(symbols, normalized)
    : addSymbol(symbols, normalized, max);
}

export function isWatched(symbols: readonly string[], symbol: string): boolean {
  return symbols.includes(symbol.trim().toUpperCase());
}
