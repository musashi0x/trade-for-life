import type { ScanResponse, ScannerSettings, Timeframe } from '@/types';
import { DEFAULT_SETTINGS } from '@/lib/constants';
import { ApiError, API_BASE_URL, type TokenSource } from './marketData';

/**
 * Reads the shared screener from the backend.
 *
 * The rows are computed once by the worker; the timeframe list is a filter over them and
 * never triggers a rescan, so asking for a narrow set costs the server nothing extra.
 */
export class ScanClient {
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

  async scan(timeframes?: readonly Timeframe[]): Promise<ScanResponse> {
    const query =
      timeframes && timeframes.length > 0
        ? `?${new URLSearchParams({ timeframes: timeframes.join(',') })}`
        : '';

    // The screener shares the market-data group's access rule, so it carries a token on the
    // same terms: sent when there is one, absent when there is not.
    const headers: Record<string, string> = { accept: 'application/json' };
    const token = await this.getToken?.();
    if (token) headers.authorization = `Bearer ${token}`;

    const response = await this.fetchImpl(`${this.baseUrl}/v1/scan${query}`, { headers });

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

/**
 * Whether the worker's screener answers the same question as these settings.
 *
 * The worker classifies with one fixed configuration (`apps/api/cmd/worker/main.go`), which
 * mirrors the web defaults. Only a browser on those settings may be shown the server's rows:
 * anything else would display one answer and replace it with a different one a sweep later.
 * Alert-only settings (cooldown, mute, cross timeframes, notifications) do not change a row.
 */
export function matchesServerScan(settings: ScannerSettings): boolean {
  const sameList = <T>(a: readonly T[], b: readonly T[]) =>
    a.length === b.length && a.every((value, i) => value === b[i]);

  return (
    sameList(settings.emaPeriods, DEFAULT_SETTINGS.emaPeriods) &&
    sameList(
      [...settings.enabledTimeframes].sort(),
      [...DEFAULT_SETTINGS.enabledTimeframes].sort(),
    ) &&
    settings.formationWindow === DEFAULT_SETTINGS.formationWindow &&
    settings.touchThreshold === DEFAULT_SETTINGS.touchThreshold &&
    settings.minAlignedTimeframes === DEFAULT_SETTINGS.minAlignedTimeframes &&
    settings.anchorTimeframe === DEFAULT_SETTINGS.anchorTimeframe &&
    settings.minQuoteVolume24h === DEFAULT_SETTINGS.minQuoteVolume24h
  );
}
