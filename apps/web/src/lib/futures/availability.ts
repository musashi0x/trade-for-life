import { ApiError } from '@/lib/api/marketData';

/**
 * Whether this deployment serves paper futures, from one premium-index read. The route is
 * mounted exactly when the futures routes are, so a 404 means the flag is off; any other API
 * answer (200, a 400 for the symbol, a 409 for a stale price) means it is on. A failure that is
 * not an API answer (network, signed out) reads as "unknown", which hides the entry point
 * rather than linking to a page that may not exist. The read goes through the signed-in client
 * because public data may itself require a session (RequireAuth), where an anonymous probe
 * would get a 401 for a route that does not exist. It never creates a futures wallet.
 */
export async function probeFuturesAvailable(readIndex: () => Promise<unknown>): Promise<boolean> {
  try {
    await readIndex();
    return true;
  } catch (err) {
    return err instanceof ApiError && err.status !== 404 && err.status !== 401;
  }
}
