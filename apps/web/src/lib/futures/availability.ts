import { API_BASE_URL } from '@/lib/api/marketData';

/**
 * Whether this deployment serves paper futures. It probes the public premium index, which is
 * mounted exactly when the futures routes are: a 404 means the flag is off. Any other answer
 * (200, a 400 for the symbol, a 409 for a stale price) means the route exists. A network
 * failure reads as "unknown", which hides the entry point rather than linking to a page that
 * may not exist. Unauthenticated on purpose, so probing never creates a futures wallet.
 */
export async function probeFuturesAvailable(
  fetchImpl: typeof fetch = globalThis.fetch.bind(globalThis),
  baseUrl: string = API_BASE_URL,
): Promise<boolean> {
  try {
    const response = await fetchImpl(`${baseUrl.replace(/\/$/, '')}/v1/futures/premiumIndex?symbol=BTCUSDT`, {
      headers: { accept: 'application/json' },
    });
    return response.status !== 404;
  } catch {
    return false;
  }
}
