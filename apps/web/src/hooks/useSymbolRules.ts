'use client';

import { useEffect, useState } from 'react';
import type { PaperSymbolRules } from '@trade-for-life/contracts';
import { ApiError } from '@/lib/api/marketData';
import type { PaperClient } from '@/lib/api/paperClient';

/** The server marks the rules cacheable for an hour; this cache matches it. */
const RULES_TTL_MS = 60 * 60 * 1000;

export type SymbolRulesStatus = 'loading' | 'ready' | 'unavailable' | 'error';

export interface SymbolRulesResult {
  rules: PaperSymbolRules | null;
  status: SymbolRulesStatus;
}

interface CacheEntry {
  at: number;
  promise: Promise<PaperSymbolRules>;
}

// Per tab, per symbol. A rejected fetch is evicted so the next mount asks again instead of
// replaying a transient failure for an hour.
const cache = new Map<string, CacheEntry>();

function loadRules(client: PaperClient, symbol: string): Promise<PaperSymbolRules> {
  const hit = cache.get(symbol);
  if (hit && Date.now() - hit.at < RULES_TTL_MS) return hit.promise;
  const promise = client.getSymbolRules(symbol);
  cache.set(symbol, { at: Date.now(), promise });
  promise.catch(() => {
    if (cache.get(symbol)?.promise === promise) cache.delete(symbol);
  });
  return promise;
}

interface Loaded {
  symbol: string;
  rules: PaperSymbolRules | null;
  status: Exclude<SymbolRulesStatus, 'loading'>;
}

/**
 * The symbol's trading rules (tick, step, minimum order value, fee rates) for display-time
 * help in the order forms. The server stays authoritative; without rules the forms still
 * submit, they just cannot snap or warn.
 *
 * `unavailable` is the server's `PAPER_SYMBOL_UNAVAILABLE`: the pair cannot be paper traded.
 */
export function useSymbolRules(client: PaperClient | null, symbol: string): SymbolRulesResult {
  const [loaded, setLoaded] = useState<Loaded | null>(null);

  useEffect(() => {
    if (!client) return;
    let current = true;
    loadRules(client, symbol)
      .then((rules) => {
        if (current) setLoaded({ symbol, rules, status: 'ready' });
      })
      .catch((error: unknown) => {
        if (!current) return;
        const unavailable = error instanceof ApiError && error.code === 'PAPER_SYMBOL_UNAVAILABLE';
        setLoaded({ symbol, rules: null, status: unavailable ? 'unavailable' : 'error' });
      });
    return () => {
      current = false;
    };
  }, [client, symbol]);

  // Decided at render from the symbol rather than by clearing state on the way in: a result
  // for the previous pair is not an answer for this one.
  if (!loaded || loaded.symbol !== symbol) return { rules: null, status: 'loading' };
  return { rules: loaded.rules, status: loaded.status };
}
