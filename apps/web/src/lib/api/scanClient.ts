import type { ScanResponse, Timeframe } from '@/types';
import { ApiError, API_BASE_URL } from './marketData';

/**
 * Reads the shared screener from the backend.
 *
 * The rows are computed once by the worker; the timeframe list is a filter over them and
 * never triggers a rescan, so asking for a narrow set costs the server nothing extra.
 */
export class ScanClient {
  private readonly baseUrl: string;
  private readonly fetchImpl: typeof fetch;

  constructor(options: { baseUrl?: string; fetchImpl?: typeof fetch } = {}) {
    this.baseUrl = (options.baseUrl ?? API_BASE_URL).replace(/\/$/, '');
    this.fetchImpl = options.fetchImpl ?? globalThis.fetch.bind(globalThis);
  }

  async scan(timeframes?: readonly Timeframe[]): Promise<ScanResponse> {
    const query =
      timeframes && timeframes.length > 0
        ? `?${new URLSearchParams({ timeframes: timeframes.join(',') })}`
        : '';

    const response = await this.fetchImpl(`${this.baseUrl}/v1/scan${query}`, {
      headers: { accept: 'application/json' },
    });

    if (!response.ok) {
      let code = 'http_error';
      let message = `request failed: ${response.status}`;
      try {
        const body = (await response.json()) as {
          error?: { code?: string; message?: string };
        };
        if (body?.error?.code) {
          code = body.error.code;
          message = body.error.message || message;
        }
      } catch {
        // Left as the status-derived default.
      }
      throw new ApiError(message, response.status, code);
    }

    return (await response.json()) as ScanResponse;
  }
}

/** What the status bar needs to say about the freshness of the server's results. */
export interface ScanFreshness {
  /** Rows the backend is serving for the requested timeframes. */
  rows: number;
  /** Rows whose every requested timeframe is behind the candle clock. */
  staleRows: number;
  /** When the backend answered, so a frozen worker is visible as an ageing timestamp. */
  serverAt: string | null;
}

export function freshnessOf(response: ScanResponse): ScanFreshness {
  return {
    rows: response.count,
    staleRows: response.results.filter((row) => row.stale).length,
    serverAt: response.serverAt,
  };
}
