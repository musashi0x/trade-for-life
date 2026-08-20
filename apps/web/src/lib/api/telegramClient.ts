import type {
  TelegramLinkResponse,
  TelegramLinkStatus,
  WatchlistDirection,
} from '@trade-for-life/contracts';
import { ApiError, API_BASE_URL, retryDelayMs, type TokenSource } from './marketData';

export type { TokenSource };

/** `PUT /v1/telegram/opt-out` request body. */
export interface UpdateOptOutRequest {
  symbols: string[];
}

/** `PUT /v1/watchlist/:symbol/telegram-direction` request body. */
export interface UpdateWatchlistDirectionRequest {
  direction: WatchlistDirection;
}

/** `PUT /v1/watchlist/:symbol/telegram-direction` response. */
export interface UpdateWatchlistDirectionResponse {
  symbol: string;
  direction: WatchlistDirection;
}

export interface TelegramClientOptions {
  getToken: TokenSource;
  baseUrl?: string;
  fetchImpl?: typeof fetch;
  sleep?: (ms: number) => Promise<void>;
}

/**
 * Reads and writes the user's Telegram delivery settings through the Go API.
 *
 * Every request carries the Clerk session token as a bearer token and nothing else
 * that identifies the account. The API derives the owner from the verified token.
 */
export class TelegramClient {
  private readonly getToken: TokenSource;
  private readonly baseUrl: string;
  private readonly fetchImpl: typeof fetch;
  private readonly sleep: (ms: number) => Promise<void>;

  constructor(options: TelegramClientOptions) {
    this.getToken = options.getToken;
    this.baseUrl = (options.baseUrl ?? API_BASE_URL).replace(/\/$/, '');
    this.fetchImpl = options.fetchImpl ?? globalThis.fetch.bind(globalThis);
    this.sleep = options.sleep ?? ((ms) => new Promise((r) => setTimeout(r, ms)));
  }

  private async request<T>(path: string, init: RequestInit = {}): Promise<T> {
    const token = await this.getToken();
    if (!token) throw new Error('not signed in');

    const headers = new Headers(init.headers);
    headers.set('authorization', `Bearer ${token}`);
    headers.set('accept', 'application/json');
    if (init.body !== undefined) headers.set('content-type', 'application/json');

    const response = await this.fetchImpl(`${this.baseUrl}${path}`, { ...init, headers });

    if (response.ok) {
      return response.status === 204
        ? (undefined as T)
        : ((await response.json()) as T);
    }

    const error = await toApiError(response);

    if (response.status === 429) {
      const header = response.headers.get('retry-after');
      await this.sleep(header ? Number(header) * 1000 : retryDelayMs(1));
      const retried = await this.fetchImpl(`${this.baseUrl}${path}`, { ...init, headers });
      if (retried.ok) {
        return retried.status === 204
          ? (undefined as T)
          : ((await retried.json()) as T);
      }
      throw await toApiError(retried);
    }

    throw error;
  }

  /** `POST /v1/telegram/link` — mints a one-time token, returns the deep link. */
  createLink(): Promise<TelegramLinkResponse> {
    return this.request<TelegramLinkResponse>('/v1/telegram/link', { method: 'POST' });
  }

  /** `DELETE /v1/telegram/link` — sets revoked_at on the user's row. */
  revokeLink(): Promise<void> {
    return this.request<void>('/v1/telegram/link', { method: 'DELETE' });
  }

  /** `GET /v1/telegram/status` — link state + opt-out + masked chat_id. */
  getStatus(): Promise<TelegramLinkStatus> {
    return this.request<TelegramLinkStatus>('/v1/telegram/status');
  }

  /** `PUT /v1/telegram/opt-out` — replaces the user's opt-out list (cap 500). */
  setOptOut(symbols: string[]): Promise<TelegramLinkStatus> {
    const body: UpdateOptOutRequest = { symbols };
    return this.request<TelegramLinkStatus>('/v1/telegram/opt-out', {
      method: 'PUT',
      body: JSON.stringify(body),
    });
  }

  /** `PUT /v1/watchlist/:symbol/telegram-direction` — sets the direction for a watchlist row. */
  setWatchlistDirection(
    symbol: string,
    direction: WatchlistDirection,
  ): Promise<UpdateWatchlistDirectionResponse> {
    const body: UpdateWatchlistDirectionRequest = { direction };
    return this.request<UpdateWatchlistDirectionResponse>(
      `/v1/watchlist/${encodeURIComponent(symbol)}/telegram-direction`,
      { method: 'PUT', body: JSON.stringify(body) },
    );
  }
}

// toApiError is a small helper that decodes the standard error envelope.
// A non-JSON or unexpected response still produces an Error so the caller
// has something to render; the response is preserved on the Error for logs.
async function toApiError(response: Response): Promise<Error> {
  let payload: unknown = undefined;
  try {
    payload = await response.json();
  } catch {
    const text = await response.text().catch(() => '');
    return new ApiError(
      response.statusText || 'request failed',
      response.status,
      '',
    );
  }
  if (
    typeof payload === 'object' &&
    payload !== null &&
    'error' in payload &&
    typeof (payload as { error: { code?: string; message?: string } }).error === 'object'
  ) {
    const e = (payload as { error: { code?: string; message?: string } }).error;
    return new ApiError(
      e.message || response.statusText || 'request failed',
      response.status,
      e.code || '',
    );
  }
  return new ApiError(
    response.statusText || 'request failed',
    response.status,
    '',
  );
}
