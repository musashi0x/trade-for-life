import type {
  SignalDirection,
  SignalKind,
  SignalsResponse,
  SignalTimeframe,
} from '@trade-for-life/contracts';
import { ApiError, API_BASE_URL, NetworkError, type TokenSource } from './marketData';

/** One page request against the feed. Every field is optional; omitted means "any". */
export interface SignalsQuery {
  kind?: SignalKind;
  timeframe?: SignalTimeframe;
  direction?: SignalDirection;
  /** Restricts the feed to these symbols, at most 50 (the watchlist cap). */
  symbols?: readonly string[];
  /** The previous page's `nextBefore`, to read further back. */
  before?: string;
  limit?: number;
}

/**
 * The API answered 404: the signals route is not mounted because the deployment has the
 * feature switched off. A state to explain on the page, not an error to show.
 */
export class SignalsDisabledError extends Error {
  constructor() {
    super('signals are not enabled on this server');
    this.name = 'SignalsDisabledError';
  }
}

/** Builds the query string, omitting every unset filter. */
export function signalsQueryString(query: SignalsQuery): string {
  const params = new URLSearchParams();
  if (query.kind) params.set('kind', query.kind);
  if (query.timeframe) params.set('timeframe', query.timeframe);
  if (query.direction) params.set('direction', query.direction);
  if (query.symbols && query.symbols.length > 0) params.set('symbol', query.symbols.join(','));
  if (query.before) params.set('before', query.before);
  if (query.limit !== undefined) params.set('limit', String(query.limit));
  const encoded = params.toString();
  return encoded ? `?${encoded}` : '';
}

/**
 * Reads the public market signals feed.
 *
 * The feed shares the screener's access rule, so it carries a session token on the same
 * terms: sent when there is one, absent when there is not. Nothing in a request identifies
 * the account; a watchlist-only view is just the watchlist's symbols as a filter.
 */
export class SignalsClient {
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

  async list(query: SignalsQuery = {}, signal?: AbortSignal): Promise<SignalsResponse> {
    const url = `${this.baseUrl}/v1/signals${signalsQueryString(query)}`;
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

    if (response.status === 404) throw new SignalsDisabledError();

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

    return (await response.json()) as SignalsResponse;
  }
}
