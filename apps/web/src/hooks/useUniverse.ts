'use client';

import { useEffect, useState } from 'react';
import type { SymbolInfo } from '@trade-for-life/contracts';
import type { MarketDataClient } from '@/lib/api/marketData';

export interface UniverseResult {
  symbols: readonly SymbolInfo[];
  bySymbol: ReadonlyMap<string, SymbolInfo>;
  status: 'loading' | 'ready' | 'error';
}

interface Loaded {
  symbols: SymbolInfo[];
  bySymbol: Map<string, SymbolInfo>;
  failed: boolean;
}

/**
 * Every eligible pair, for the symbol picker and as the pair header's fallback when the live
 * stream is off. The volume floor is 0 so any pair the backend serves can be opened; the list
 * arrives sorted highest-volume first. Loaded once per mount; a 24h figure from a snapshot a
 * few minutes old is fine for a fallback.
 */
export function useUniverse(client: MarketDataClient): UniverseResult {
  const [loaded, setLoaded] = useState<Loaded | null>(null);

  useEffect(() => {
    let current = true;
    client
      .fetchUniverse({ minQuoteVolume24h: 0 })
      .then((symbols) => {
        if (!current) return;
        setLoaded({ symbols, bySymbol: new Map(symbols.map((s) => [s.symbol, s])), failed: false });
      })
      .catch(() => {
        if (current) setLoaded({ symbols: [], bySymbol: new Map(), failed: true });
      });
    return () => {
      current = false;
    };
  }, [client]);

  if (!loaded) return { symbols: [], bySymbol: EMPTY, status: 'loading' };
  return {
    symbols: loaded.symbols,
    bySymbol: loaded.bySymbol,
    status: loaded.failed ? 'error' : 'ready',
  };
}

const EMPTY: ReadonlyMap<string, SymbolInfo> = new Map();
