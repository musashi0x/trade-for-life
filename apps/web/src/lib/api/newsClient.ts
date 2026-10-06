import type { NewsCategory, NewsResponse, NewsSource } from '@trade-for-life/contracts';
import { ApiError, API_BASE_URL, NetworkError, type TokenSource } from './marketData';

/** One page request against the news feed. Every field is optional; omitted means "any". */
export interface NewsQuery {
  /** Restricts the feed to these sources. */
  sources?: readonly NewsSource[];
  category?: NewsCategory;
  /** Restricts the feed to items tagged with these symbols, at most 50 (the watchlist cap). */
  symbols?: readonly string[];
  /** The previous page's `nextBefore`, to read further back. */
  before?: string;
  limit?: number;
}

/**
 * The API answered 404: the news route is not mounted because the deployment has the
 * feature switched off. A state to explain on the page, not an error to show.
 */
export class NewsDisabledError extends Error {
  constructor() {
    super('news is not enabled on this server');
    this.name = 'NewsDisabledError';
  }
}

/** Builds the query string, omitting every unset filter. */
export function newsQueryString(query: NewsQuery): string {
  const params = new URLSearchParams();
  if (query.sources && query.sources.length > 0) params.set('source', query.sources.join(','));
  if (query.category) params.set('category', query.category);
  if (query.symbols && query.symbols.length > 0) params.set('symbol', query.symbols.join(','));
  if (query.before) params.set('before', query.before);
  if (query.limit !== undefined) params.set('limit', String(query.limit));
  const encoded = params.toString();
  return encoded ? `?${encoded}` : '';
}

/**
 * Reads the public news feed.
 *
 * The feed shares the screener's access rule, so it carries a session token on the same
 * terms: sent when there is one, absent when there is not. Nothing in a request identifies
 * the account; a watchlist-only view is just the watchlist's symbols as a filter.
 */
export class NewsClient {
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

  async list(query: NewsQuery = {}, signal?: AbortSignal): Promise<NewsResponse> {
    const url = `${this.baseUrl}/v1/news${newsQueryString(query)}`;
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

    if (response.status === 404) throw new NewsDisabledError();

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

    return (await response.json()) as NewsResponse;
  }
}
