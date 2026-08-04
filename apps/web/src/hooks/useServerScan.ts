'use client';

import { useEffect, useMemo, useState } from 'react';
import type { Timeframe } from '@/types';
import { ScanClient, freshnessOf, type ScanFreshness } from '@/lib/api/scanClient';
import { useSessionToken } from './useSessionToken';

/**
 * How often the server's screener is polled for freshness.
 *
 * Matched to the worker's cycle: polling faster would ask the same question repeatedly
 * between the only two moments the answer can change — a cycle finishing, or a candle
 * closing.
 */
const POLL_MS = 60_000;

/**
 * Whether to read the server's scan results at all.
 *
 * The browser still runs its own scan; this is the flag that lets the server-side path be
 * watched alongside it before anything depends on it. Cleanup removes the flag once
 * server-side scanning has run stably, at which point the client-side scan goes with it.
 */
export const SERVER_SCAN_ENABLED = process.env.NEXT_PUBLIC_SERVER_SCAN === 'true';

/**
 * Reports how fresh the backend's shared results are.
 *
 * It reads only the freshness, not the rows: the screener on screen is still the browser's
 * own computation, and rendering two sources at once would show a user two answers to the
 * same question.
 */
export function useServerScan(timeframes: readonly Timeframe[]): ScanFreshness | null {
  const [freshness, setFreshness] = useState<ScanFreshness | null>(null);
  const getToken = useSessionToken();
  const client = useMemo(() => new ScanClient({ getToken }), [getToken]);

  // Joined rather than passed as an array, so a caller re-rendering with an equal-but-new
  // array does not restart the poll.
  const key = timeframes.join(',');

  useEffect(() => {
    if (!SERVER_SCAN_ENABLED) return;

    let cancelled = false;
    const read = async () => {
      try {
        const response = await client.scan(key ? (key.split(',') as Timeframe[]) : undefined);
        if (!cancelled) setFreshness(freshnessOf(response));
      } catch {
        // A failed read leaves the last known freshness in place: it is stale information
        // about staleness, which is still better than blanking the indicator.
      }
    };

    void read();
    const timer = setInterval(() => void read(), POLL_MS);
    return () => {
      cancelled = true;
      clearInterval(timer);
    };
  }, [client, key]);

  return freshness;
}
