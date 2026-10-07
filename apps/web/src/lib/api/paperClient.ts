import type {
  ApiErrorResponse,
  PaperAccount,
  PaperActivityResponse,
  PaperDeposit,
  PaperDepositRequest,
  PaperEquityResponse,
  PaperFillsResponse,
  PaperOrder,
  PaperOrderList,
  PaperOrdersResponse,
  PaperSymbolRules,
  PlacePaperOcoRequest,
  PlacePaperOrderRequest,
  PlacePaperOrderResponse,
} from '@trade-for-life/contracts';
import { ApiError, API_BASE_URL, retryDelayMs, type TokenSource } from './marketData';

export type { TokenSource };

export interface PaperClientOptions {
  getToken: TokenSource;
  baseUrl?: string;
  fetchImpl?: typeof fetch;
  sleep?: (ms: number) => Promise<void>;
  /** Source of `clientOrderId`s and deposit `clientRef`s. Defaults to `crypto.randomUUID`; injectable for tests. */
  idGenerator?: () => string;
}

/**
 * Talks to the paper-trading endpoints (`/v1/paper/*`) of the Go API.
 *
 * Every request carries the Clerk session token as a bearer token and nothing else that
 * identifies the account; the API derives the owner from the verified token. Money fields
 * are decimal strings end to end and are passed through untouched.
 */
export class PaperClient {
  private readonly getToken: TokenSource;
  private readonly baseUrl: string;
  private readonly fetchImpl: typeof fetch;
  private readonly sleep: (ms: number) => Promise<void>;
  private readonly idGenerator: () => string;

  constructor(options: PaperClientOptions) {
    this.getToken = options.getToken;
    this.baseUrl = (options.baseUrl ?? API_BASE_URL).replace(/\/$/, '');
    this.fetchImpl = options.fetchImpl ?? globalThis.fetch.bind(globalThis);
    this.sleep = options.sleep ?? ((ms) => new Promise((r) => setTimeout(r, ms)));
    this.idGenerator = options.idGenerator ?? (() => crypto.randomUUID());
  }

  private async request<T>(path: string, init: RequestInit = {}): Promise<T> {
    const token = await this.getToken();
    if (!token) throw new Error('not signed in');

    const headers = new Headers(init.headers);
    headers.set('authorization', `Bearer ${token}`);
    headers.set('accept', 'application/json');
    if (init.body !== undefined) headers.set('content-type', 'application/json');

    const url = `${this.baseUrl}${path}`;
    const response = await this.fetchImpl(url, { ...init, headers });
    if (response.ok) return decode<T>(response);

    if (response.status === 429) {
      // One retry, same body: a placement carries its clientOrderId, so a retry that races
      // an already-accepted first attempt returns that order instead of creating a second.
      const header = response.headers.get('retry-after');
      await this.sleep(header ? Number(header) * 1000 : retryDelayMs(1));
      const retried = await this.fetchImpl(url, { ...init, headers });
      if (retried.ok) return decode<T>(retried);
      throw await toApiError(retried);
    }

    throw await toApiError(response);
  }

  /** `GET /v1/paper/account` — the server creates the account on first call. */
  getAccount(): Promise<PaperAccount> {
    return this.request<PaperAccount>('/v1/paper/account');
  }

  /** `POST /v1/paper/account/reset` — cancels open orders and restores the starting balance. */
  resetAccount(): Promise<PaperAccount> {
    return this.request<PaperAccount>('/v1/paper/account/reset', { method: 'POST' });
  }

  /**
   * `POST /v1/paper/account/deposit` — add virtual USDT to the free balance.
   *
   * A `clientRef` is generated when the caller omits one, before the first request goes out, so
   * any retry of this call (including the 429 retry inside `request`) credits at most once. A
   * deposit over the per-request or account limit is a 400 `PAPER_DEPOSIT_LIMIT` whose message
   * names the figures. The response is the deposit, whether it was just created (201) or an
   * earlier one replayed (200); refetch the account for the new balances.
   */
  deposit(request: PaperDepositRequest): Promise<PaperDeposit> {
    const body: PaperDepositRequest = {
      ...request,
      clientRef: request.clientRef || this.idGenerator(),
    };
    return this.request<PaperDeposit>('/v1/paper/account/deposit', {
      method: 'POST',
      body: JSON.stringify(body),
    });
  }

  /**
   * `POST /v1/paper/orders`.
   *
   * A `clientOrderId` is generated when the caller omits one, before the first request goes
   * out, so any retry of this call (including the 429 retry inside `request`) is idempotent.
   */
  placeOrder(order: PlacePaperOrderRequest): Promise<PlacePaperOrderResponse> {
    const body: PlacePaperOrderRequest = {
      ...order,
      clientOrderId: order.clientOrderId || this.idGenerator(),
    };
    return this.request<PlacePaperOrderResponse>('/v1/paper/orders', {
      method: 'POST',
      body: JSON.stringify(body),
    });
  }

  /**
   * `POST /v1/paper/orderList/oco` — an OCO list (a post-only limit leg and a stop-limit leg).
   *
   * A `listClientOrderId` is generated when the caller omits one, before the first request goes
   * out, so any retry of this call is idempotent, exactly as for `placeOrder`.
   */
  placeOco(list: PlacePaperOcoRequest): Promise<PaperOrderList> {
    const body: PlacePaperOcoRequest = {
      ...list,
      listClientOrderId: list.listClientOrderId || this.idGenerator(),
    };
    return this.request<PaperOrderList>('/v1/paper/orderList/oco', {
      method: 'POST',
      body: JSON.stringify(body),
    });
  }

  /**
   * `DELETE /v1/paper/orderList/:id` — cancels both legs; 404 when unknown, 409
   * `PAPER_ORDER_NOT_OPEN` when the list is already done. Cancelling either leg through
   * `cancelOrder` cancels the whole list too.
   */
  cancelOrderList(id: string): Promise<PaperOrderList> {
    return this.request<PaperOrderList>(`/v1/paper/orderList/${encodeURIComponent(id)}`, {
      method: 'DELETE',
    });
  }

  /** `GET /v1/paper/orders?status=open|all&cursor=`. */
  listOrders(
    params: { status?: 'open' | 'all'; cursor?: string | null } = {},
  ): Promise<PaperOrdersResponse> {
    const query = new URLSearchParams();
    if (params.status) query.set('status', params.status);
    if (params.cursor) query.set('cursor', params.cursor);
    return this.request<PaperOrdersResponse>(`/v1/paper/orders${suffix(query)}`);
  }

  /** `DELETE /v1/paper/orders/:id` — 404 when unknown, 409 `PAPER_ORDER_NOT_OPEN` when settled. */
  cancelOrder(id: string): Promise<PaperOrder> {
    return this.request<PaperOrder>(`/v1/paper/orders/${encodeURIComponent(id)}`, {
      method: 'DELETE',
    });
  }

  /** `GET /v1/paper/fills?cursor=`. */
  listFills(params: { cursor?: string | null } = {}): Promise<PaperFillsResponse> {
    const query = new URLSearchParams();
    if (params.cursor) query.set('cursor', params.cursor);
    return this.request<PaperFillsResponse>(`/v1/paper/fills${suffix(query)}`);
  }

  /**
   * `GET /v1/paper/activity?after=<seq>&limit=`.
   *
   * `after` omitted means 0. The response's `nextCursor` is the last returned seq, or the
   * given `after` when nothing is new.
   */
  getActivity(params: { after?: number; limit?: number } = {}): Promise<PaperActivityResponse> {
    const query = new URLSearchParams();
    if (params.after !== undefined) query.set('after', String(params.after));
    if (params.limit !== undefined) query.set('limit', String(params.limit));
    return this.request<PaperActivityResponse>(`/v1/paper/activity${suffix(query)}`);
  }

  /**
   * `GET /v1/paper/rules/:symbol` — the symbol's filters, trailing bounds and fee rates, for
   * display-time help only (the server re-validates every order). The response is cacheable
   * for an hour; an untradable symbol is a 400 `PAPER_SYMBOL_UNAVAILABLE`.
   */
  getSymbolRules(symbol: string): Promise<PaperSymbolRules> {
    return this.request<PaperSymbolRules>(`/v1/paper/rules/${encodeURIComponent(symbol)}`);
  }

  /** `GET /v1/paper/equity?from=<ISO>&to=<ISO>`. */
  getEquity(params: { from?: string; to?: string } = {}): Promise<PaperEquityResponse> {
    const query = new URLSearchParams();
    if (params.from) query.set('from', params.from);
    if (params.to) query.set('to', params.to);
    return this.request<PaperEquityResponse>(`/v1/paper/equity${suffix(query)}`);
  }
}

export function suffix(query: URLSearchParams): string {
  const s = query.toString();
  return s ? `?${s}` : '';
}

export async function decode<T>(response: Response): Promise<T> {
  return response.status === 204 ? (undefined as T) : ((await response.json()) as T);
}

/**
 * Decodes the standard error envelope into an ApiError, keeping `details`.
 *
 * A body that is not the envelope (a proxy's HTML page, an empty 502) still produces an
 * ApiError carrying the status, so callers can branch on `status` alone.
 */
export async function toApiError(response: Response): Promise<ApiError> {
  let code = 'http_error';
  let message = response.statusText || `request failed: ${response.status}`;
  let details: Record<string, unknown> | undefined;

  try {
    const body = (await response.json()) as Partial<ApiErrorResponse> | null;
    if (body?.error?.code) {
      code = body.error.code;
      message = body.error.message || message;
      details = body.error.details;
    }
  } catch {
    // Left as the status-derived default.
  }

  return new ApiError(message, response.status, code, details);
}
