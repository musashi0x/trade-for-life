'use client';

import { useAuth } from '@clerk/nextjs';
import { useEffect, useRef, useState } from 'react';
import { MarketDataClient } from '@/lib/api/marketData';
import type { TokenSource } from '@/lib/api/marketData';

/**
 * The current session's token source behind a stable identity.
 *
 * Clerk's `getToken` can change identity between renders; a client or a stream built on it
 * would be rebuilt (and a stream reconnected) every time. The latest function is kept in a ref
 * written by an effect, and the returned source reads through it, so it always asks the current
 * session for a fresh token without ever changing identity itself.
 */
export function useStableTokenSource(): TokenSource {
  const { getToken } = useAuth();
  const ref = useRef(getToken);
  useEffect(() => {
    ref.current = getToken;
  });
  const [source] = useState<TokenSource>(() => () => ref.current());
  return source;
}

/**
 * A market-data client (`/v1/universe`, `/v1/klines`) for the trading workspace, built once per
 * mount. It sends the session token when there is one, like the scanner's client: market data
 * is public on a developer's machine and behind a session in production.
 */
export function useMarketDataClient(): MarketDataClient {
  const getToken = useStableTokenSource();
  const [client] = useState(() => new MarketDataClient({ getToken }));
  return client;
}
