import type { WatchlistRow } from '@trade-for-life/contracts';

import type { ScannerSettings } from '@/types';
import { ApiError, API_BASE_URL, retryDelayMs, type TokenSource } from './marketData';

// Re-exported from where it is now defined: every client in this directory can carry a
// session token, so the type belongs to the lowest-level module rather than to this one.
export type { TokenSource };

/** `GET /v1/watchlist` and every write that returns the resulting list. */
export interface WatchlistResponse {
  symbols: string[];
  /**
   * The same symbols with their per-row detail: Telegram direction, when the row was added,
   * and when the retention sweep will delete it. Every watchlist endpoint answers with this,
   * including the writes, so a client can refresh a row's expiry from the response to the
   * request that just changed it.
   */
  rows: WatchlistRow[];
  count: number;
  /** The server's cap. Read from the response rather than hardcoded, so the two cannot drift. */
  max: number;
}

/** `GET /v1/settings`. */
export interface SettingsResponse {
  settings: ScannerSettings;
  /**
   * False when the account has never saved settings and is being served the defaults. The
   * first-sign-in migration prompt depends on that distinction.
   */
  saved: boolean;
}

/** Thrown when a request needs a session and there is none. */
export class NotSignedInError extends Error {
  constructor() {
    super('not signed in');
    this.name = 'NotSignedInError';
  }
}

export interface AccountClientOptions {
  getToken: TokenSource;
  baseUrl?: string;
  fetchImpl?: typeof fetch;
  sleep?: (ms: number) => Promise<void>;
}

/**
 * Reads and writes account state through the Go API.
 *
 * Every request carries the Clerk session token as a bearer token and nothing else that
 * identifies the account. The API derives the owner from the verified token, so sending an
 * account identifier would at best be ignored and at worst invite a server that trusts it.
 */
export class AccountClient {
  private readonly getToken: TokenSource;
  private readonly baseUrl: string;
  private readonly fetchImpl: typeof fetch;
  private readonly sleep: (ms: number) => Promise<void>;

  constructor(options: AccountClientOptions) {
    this.getToken = options.getToken;
    this.baseUrl = (options.baseUrl ?? API_BASE_URL).replace(/\/$/, '');
    this.fetchImpl = options.fetchImpl ?? globalThis.fetch.bind(globalThis);
    this.sleep = options.sleep ?? ((ms) => new Promise((r) => setTimeout(r, ms)));
  }

  private async request<T>(path: string, init: RequestInit = {}): Promise<T> {
    // Fetched per request rather than cached: Clerk rotates the session token, and a stale
    // one produces a 401 that looks like a sign-out to the user.
    const token = await this.getToken();
    if (!token) throw new NotSignedInError();

    const headers = new Headers(init.headers);
    headers.set('authorization', `Bearer ${token}`);
    headers.set('accept', 'application/json');
    if (init.body !== undefined) headers.set('content-type', 'application/json');

    const response = await this.fetchImpl(`${this.baseUrl}${path}`, { ...init, headers });

    if (response.ok) {
      return response.status === 204 ? (undefined as T) : ((await response.json()) as T);
    }

    const error = await toApiError(response);

    // One retry on a rate-limit rejection, honouring the delay the server asked for. More
    // than one would queue user edits behind a limit they are already over.
    if (response.status === 429) {
      const header = response.headers.get('retry-after');
      await this.sleep(header ? Number(header) * 1000 : retryDelayMs(0));
      const retried = await this.fetchImpl(`${this.baseUrl}${path}`, { ...init, headers });
      if (retried.ok) {
        return retried.status === 204 ? (undefined as T) : ((await retried.json()) as T);
      }
      throw await toApiError(retried);
    }

    throw error;
  }

  watchlist(): Promise<WatchlistResponse> {
    return this.request<WatchlistResponse>('/v1/watchlist');
  }

  addWatchlistSymbol(symbol: string): Promise<WatchlistResponse> {
    return this.request<WatchlistResponse>(
      `/v1/watchlist/${encodeURIComponent(symbol)}`,
      { method: 'PUT' },
    );
  }

  removeWatchlistSymbol(symbol: string): Promise<WatchlistResponse> {
    return this.request<WatchlistResponse>(
      `/v1/watchlist/${encodeURIComponent(symbol)}`,
      { method: 'DELETE' },
    );
  }

  /** Replaces the whole list, which is what an import and the first-sign-in migration do. */
  replaceWatchlist(symbols: string[]): Promise<WatchlistResponse> {
    return this.request<WatchlistResponse>('/v1/watchlist', {
      method: 'PUT',
      body: JSON.stringify({ symbols }),
    });
  }

  settings(): Promise<SettingsResponse> {
    return this.request<SettingsResponse>('/v1/settings');
  }

  saveSettings(settings: ScannerSettings): Promise<SettingsResponse> {
    return this.request<SettingsResponse>('/v1/settings', {
      method: 'PUT',
      body: JSON.stringify(settings),
    });
  }
}

async function toApiError(response: Response): Promise<ApiError> {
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
    // Left as the status-derived default: a gateway can answer before the API does, and
    // losing the status code to a JSON parse error would hide that.
  }

  return new ApiError(message, response.status, code, details);
}
