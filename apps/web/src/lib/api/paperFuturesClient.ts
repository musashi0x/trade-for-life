import type {
  FuturesPremiumIndex,
  PaperFuturesAccount,
  PaperFuturesActivityResponse,
  PaperFuturesEquityPoint,
  PaperFuturesFill,
  PaperFuturesIncome,
  PaperFuturesIncomeType,
  PaperFuturesLeverageRequest,
  PaperFuturesMarginRequest,
  PaperFuturesOrder,
  PaperFuturesOrderRequest,
  PaperFuturesPlaceResponse,
  PaperFuturesPosition,
  PaperFuturesRules,
  PaperTransferRequest,
  PaperTransferResponse,
  SignalBotBacktestRequest,
  SignalBotBacktestResult,
  SignalBotConfig,
  SignalBotConfigRequest,
  SignalBotDecisionsResponse,
  SignalBotTradesResponse,
} from '@trade-for-life/contracts';
import { API_BASE_URL, retryDelayMs, type TokenSource } from './marketData';
import { decode, suffix, toApiError } from './paperClient';

export interface PaperFuturesClientOptions {
  getToken: TokenSource;
  baseUrl?: string;
  fetchImpl?: typeof fetch;
  sleep?: (ms: number) => Promise<void>;
  /** Source of `clientOrderId`s and transfer `clientRef`s; injectable for tests. */
  idGenerator?: () => string;
}

/**
 * Talks to the paper futures endpoints (`/v1/paper/futures/*`) and the public premium index.
 *
 * Like PaperClient, the account is identified only by the Clerk bearer token, money fields are
 * decimal strings passed through untouched, and every figure derived from them (unrealized
 * PnL, liquidation price, equity) comes from the server.
 */
export class PaperFuturesClient {
  private readonly getToken: TokenSource;
  private readonly baseUrl: string;
  private readonly fetchImpl: typeof fetch;
  private readonly sleep: (ms: number) => Promise<void>;
  private readonly idGenerator: () => string;

  constructor(options: PaperFuturesClientOptions) {
    this.getToken = options.getToken;
    this.baseUrl = (options.baseUrl ?? API_BASE_URL).replace(/\/$/, '');
    this.fetchImpl = options.fetchImpl ?? globalThis.fetch.bind(globalThis);
    this.sleep = options.sleep ?? ((ms) => new Promise((r) => setTimeout(r, ms)));
    this.idGenerator = options.idGenerator ?? (() => crypto.randomUUID());
  }

  /**
   * `auth` is 'required' for account routes and 'optional' for the public premium index, which
   * still needs a session where the deployment requires one for public data (RequireAuth), so
   * the token is sent whenever there is one, as the market-data client does.
   */
  private async request<T>(path: string, init: RequestInit = {}, auth: 'required' | 'optional' = 'required'): Promise<T> {
    const headers = new Headers(init.headers);
    const token = await this.getToken();
    if (token) headers.set('authorization', `Bearer ${token}`);
    else if (auth === 'required') throw new Error('not signed in');
    headers.set('accept', 'application/json');
    if (init.body !== undefined) headers.set('content-type', 'application/json');

    const url = `${this.baseUrl}${path}`;
    const response = await this.fetchImpl(url, { ...init, headers });
    if (response.ok) return decode<T>(response);
    if (response.status === 429) {
      // One retry with the same body: placements and transfers carry their idempotency key.
      const header = response.headers.get('retry-after');
      await this.sleep(header ? Number(header) * 1000 : retryDelayMs(1));
      const retried = await this.fetchImpl(url, { ...init, headers });
      if (retried.ok) return decode<T>(retried);
      throw await toApiError(retried);
    }
    throw await toApiError(response);
  }

  /** `GET /v1/paper/futures/account`; the server creates an empty wallet on first call. */
  getAccount(): Promise<PaperFuturesAccount> {
    return this.request('/v1/paper/futures/account');
  }

  /** `POST /v1/paper/futures/transfer`; a `clientRef` is generated before the first attempt. */
  transfer(request: PaperTransferRequest): Promise<PaperTransferResponse> {
    const body: PaperTransferRequest = { ...request, clientRef: request.clientRef || this.idGenerator() };
    return this.request('/v1/paper/futures/transfer', { method: 'POST', body: JSON.stringify(body) });
  }

  /** `POST /v1/paper/futures/leverage`. */
  setLeverage(request: PaperFuturesLeverageRequest): Promise<{ symbol: string; leverage: number; maxLeverage: number }> {
    return this.request('/v1/paper/futures/leverage', { method: 'POST', body: JSON.stringify(request) });
  }

  /** `POST /v1/paper/futures/positionMargin`. */
  adjustMargin(request: PaperFuturesMarginRequest): Promise<PaperFuturesPosition> {
    return this.request('/v1/paper/futures/positionMargin', { method: 'POST', body: JSON.stringify(request) });
  }

  /** `POST /v1/paper/futures/orders`; a `clientOrderId` is generated before the first attempt. */
  placeOrder(order: PaperFuturesOrderRequest): Promise<PaperFuturesPlaceResponse> {
    const body: PaperFuturesOrderRequest = { ...order, clientOrderId: order.clientOrderId || this.idGenerator() };
    return this.request('/v1/paper/futures/orders', { method: 'POST', body: JSON.stringify(body) });
  }

  /** `DELETE /v1/paper/futures/orders/:id`. */
  cancelOrder(id: string): Promise<PaperFuturesOrder> {
    return this.request(`/v1/paper/futures/orders/${encodeURIComponent(id)}`, { method: 'DELETE' });
  }

  /** `GET /v1/paper/futures/orders?status=&symbol=&cursor=`. */
  listOrders(
    params: { status?: 'open' | 'all'; symbol?: string; cursor?: string | null } = {},
  ): Promise<{ orders: PaperFuturesOrder[]; nextCursor: string | null }> {
    const query = new URLSearchParams();
    if (params.status) query.set('status', params.status);
    if (params.symbol) query.set('symbol', params.symbol);
    if (params.cursor) query.set('cursor', params.cursor);
    return this.request(`/v1/paper/futures/orders${suffix(query)}`);
  }

  /** `GET /v1/paper/futures/positions?cursor=`: open and closed, newest first. */
  listPositions(params: { cursor?: string | null } = {}): Promise<{ positions: PaperFuturesPosition[]; nextCursor: string | null }> {
    const query = new URLSearchParams();
    if (params.cursor) query.set('cursor', params.cursor);
    return this.request(`/v1/paper/futures/positions${suffix(query)}`);
  }

  /** `GET /v1/paper/futures/fills?symbol=&cursor=`. */
  listFills(params: { symbol?: string; cursor?: string | null } = {}): Promise<{ fills: PaperFuturesFill[]; nextCursor: string | null }> {
    const query = new URLSearchParams();
    if (params.symbol) query.set('symbol', params.symbol);
    if (params.cursor) query.set('cursor', params.cursor);
    return this.request(`/v1/paper/futures/fills${suffix(query)}`);
  }

  /** `GET /v1/paper/futures/income?type=&cursor=`. */
  listIncome(
    params: { type?: PaperFuturesIncomeType; cursor?: string | null } = {},
  ): Promise<{ income: PaperFuturesIncome[]; nextCursor: string | null }> {
    const query = new URLSearchParams();
    if (params.type) query.set('type', params.type);
    if (params.cursor) query.set('cursor', params.cursor);
    return this.request(`/v1/paper/futures/income${suffix(query)}`);
  }

  /** `GET /v1/paper/futures/activity?after=&limit=`, on the spot feed's seq. */
  getActivity(params: { after?: number; limit?: number } = {}): Promise<PaperFuturesActivityResponse> {
    const query = new URLSearchParams();
    if (params.after !== undefined) query.set('after', String(params.after));
    if (params.limit !== undefined) query.set('limit', String(params.limit));
    return this.request(`/v1/paper/futures/activity${suffix(query)}`);
  }

  /** `GET /v1/paper/futures/equity?from=&to=`. */
  getEquity(params: { from?: string; to?: string } = {}): Promise<{ points: PaperFuturesEquityPoint[] }> {
    const query = new URLSearchParams();
    if (params.from) query.set('from', params.from);
    if (params.to) query.set('to', params.to);
    return this.request(`/v1/paper/futures/equity${suffix(query)}`);
  }

  /** `GET /v1/paper/futures/rules/:symbol`: filters, fees and leverage brackets. */
  getRules(symbol: string): Promise<PaperFuturesRules> {
    return this.request(`/v1/paper/futures/rules/${encodeURIComponent(symbol)}`);
  }

  /** `GET /v1/paper/bot`: the signal bot's configuration, or the defaults before a save. 404 when the bot is off. */
  getBotConfig(): Promise<SignalBotConfig> {
    return this.request('/v1/paper/bot');
  }

  /** `PUT /v1/paper/bot`: replaces the whole configuration. */
  putBotConfig(config: SignalBotConfigRequest): Promise<SignalBotConfig> {
    return this.request('/v1/paper/bot', { method: 'PUT', body: JSON.stringify(config) });
  }

  /** `GET /v1/paper/bot/decisions?before=&limit=`, newest first. */
  listBotDecisions(params: { before?: string | null; limit?: number } = {}): Promise<SignalBotDecisionsResponse> {
    const query = new URLSearchParams();
    if (params.before) query.set('before', params.before);
    if (params.limit !== undefined) query.set('limit', String(params.limit));
    return this.request(`/v1/paper/bot/decisions${suffix(query)}`);
  }

  /** `GET /v1/paper/bot/trades`: closed bot positions with their net PnL, and a summary. */
  listBotTrades(): Promise<SignalBotTradesResponse> {
    return this.request('/v1/paper/bot/trades');
  }

  /** `POST /v1/paper/bot/backtest`: what a configuration would have earned on stored signals. Writes nothing. */
  backtestBot(body: SignalBotBacktestRequest): Promise<SignalBotBacktestResult> {
    return this.request('/v1/paper/bot/backtest', { method: 'POST', body: JSON.stringify(body) });
  }

  /** `GET /v1/futures/premiumIndex?symbol=` (public): mark, index, funding, last price. */
  getPremiumIndex(symbol: string): Promise<FuturesPremiumIndex> {
    return this.request(`/v1/futures/premiumIndex?symbol=${encodeURIComponent(symbol)}`, {}, 'optional');
  }
}
