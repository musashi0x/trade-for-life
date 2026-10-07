import type { MarketTickersResponse } from '@trade-for-life/contracts';
import { ApiError, API_BASE_URL, NetworkError, type TokenSource } from './marketData';

/**
 * The API answered 404: the tickers route is not mounted because the deployment runs no
 * price feed (`PAPER_TRADING_ENABLED` and `MARKET_STREAM_ENABLED` both off). The strip hides
 * itself rather than showing an error.
 */
export class TickersDisabledError extends Error {
  constructor() {
    super('market tickers are not enabled on this server');
    this.name = 'TickersDisabledError';
  }
}

/**
 * Reads the busiest pairs' 24h windows for the header strip.
 *
 * A direct fetch rather than a `MarketDataClient` request: that client's gate paces the scan
 * sweep, and a header poll must neither wait behind a sweep nor stall when the scan pauses.
 */
export class TickersClient {
  private readonly baseUrl: string;
  private readonly fetchImpl: typeof fetch;
  private readonly getToken?: TokenSource;

  constructor(
    options: { baseUrl?: string; fetchImpl?: typeof fetch; getToken?: TokenSource } = {},
  ) {
    this.baseUrl = (options.baseUrl ?? API_BASE_URL).replace(/\/$/, '');
    this.fetchImpl = options.fetchImpl ?? globalThis.fetch.bind(globalThis);
    this.getToken = options.getToken;
  }

  async list(limit?: number, signal?: AbortSignal): Promise<MarketTickersResponse> {
    const query = limit === undefined ? '' : `?limit=${limit}`;
    const url = `${this.baseUrl}/v1/market/tickers${query}`;
    const headers: Record<string, string> = { accept: 'application/json' };
    const token = await this.getToken?.();
    if (token) headers.authorization = `Bearer ${token}`;

    let response: Response;
    try {
      response = await this.fetchImpl(url, { headers, signal });
    } catch (err) {
      // An abort is the caller changing its mind, not the API being unreachable.
      if (err instanceof DOMException && err.name === 'AbortError') throw err;
      throw new NetworkError(url, err);
    }

    if (response.status === 404) throw new TickersDisabledError();

    if (!response.ok) {
      let code = 'http_error';
      let message = `request failed: ${response.status}`;
      let details: Record<string, unknown> | undefined;
      try {
        const body = (await response.json()) as {
          error?: { code?: string; message?: string; details?: Record<string, unknown> };
        };
        if (body?.error?.code) {
          code = body.error.code;
          message = body.error.message || message;
          details = body.error.details;
        }
      } catch {
        // Left as the status-derived default.
      }
      throw new ApiError(message, response.status, code, details);
    }

    return (await response.json()) as MarketTickersResponse;
  }
}

/** `BTCUSDT` → `BTC/USDT`. Every pair in the universe is quoted in USDT. */
export function formatPair(symbol: string): string {
  return symbol.endsWith('USDT') && symbol.length > 4 ? `${symbol.slice(0, -4)}/USDT` : symbol;
}
