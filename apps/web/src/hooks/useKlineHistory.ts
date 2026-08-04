'use client';

import { useEffect, useState } from 'react';
import type { Candle, Timeframe } from '@/types';

export interface KlineHistory {
  candles: Candle[];
  status: 'ready' | 'loading' | 'error';
}

interface LoadedSeries {
  /** Which symbol and timeframe this series answers for. */
  key: string;
  candles: Candle[];
  failed: boolean;
}

/**
 * Candles for whichever symbol and timeframe the focus pane is showing.
 *
 * The last resolved series is kept while the next one loads, so switching frames dims the
 * chart rather than blanking it. Staleness is decided at render from the key rather than
 * by clearing state on the way in: the fetch is not cancellable, and a result for a
 * selection the user has already moved on from is not an answer to what is on screen.
 */
export function useKlineHistory(
  symbol: string,
  timeframe: Timeframe,
  load: (symbol: string, timeframe: Timeframe) => Promise<Candle[]>,
): KlineHistory {
  const key = `${symbol}:${timeframe}`;
  const [loaded, setLoaded] = useState<LoadedSeries | null>(null);

  useEffect(() => {
    let current = true;

    load(symbol, timeframe)
      .then((candles) => {
        if (current) setLoaded({ key, candles, failed: false });
      })
      .catch(() => {
        // The banner already carries scan-level failures; a chart that cannot draw says
        // so in place rather than raising a second notice for the same outage.
        if (current) setLoaded({ key, candles: [], failed: true });
      });

    return () => {
      current = false;
    };
  }, [symbol, timeframe, key, load]);

  if (!loaded) return { candles: [], status: 'loading' };
  if (loaded.key !== key) return { candles: loaded.candles, status: 'loading' };
  return { candles: loaded.candles, status: loaded.failed ? 'error' : 'ready' };
}
