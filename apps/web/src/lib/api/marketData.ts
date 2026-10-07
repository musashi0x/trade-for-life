import type {
  ApiErrorResponse,
  Candle,
  KlinesBatchResponse,
  KlinesResponse,
  SymbolInfo,
  Timeframe,
  UniverseResponse,
  UpstreamStatusResponse,
} from '@/types';
import {
  MAX_CONCURRENT_REQUESTS,
  REQUEST_BURST,
  REQUEST_MAX_RETRIES,
  REQUESTS_PER_SECOND,
} from '@/lib/constants';
import { timeframeMeta } from '@/lib/timeframes';

/**
 * Base URL of the Go API.
 *
 * The API is a separate service on its own domain, so this has to be an absolute URL in a
 * deployment. The development default points at a locally running `cmd/api`, which is what
 * `docker compose up -d && go run ./cmd/api` gives you.
 */
export const API_BASE_URL =
  process.env.NEXT_PUBLIC_API_BASE_URL?.replace(/\/$/, '') ?? 'http://localhost:8080';

/** A non-2xx response that carried the API's error envelope. */
export class ApiError extends Error {
  constructor(
    message: string,
    readonly status: number,
    readonly code: string,
    readonly details?: Record<string, unknown>,
  ) {
    super(message);
    this.name = 'ApiError';
  }

  /** True while the backend is asking the caller to slow down or come back later. */
  get isTransient(): boolean {
    return this.status === 429 || this.status >= 500;
  }
}

/**
 * A request that never produced a response.
 *
 * `fetch` reports the API being down, DNS failing, and a CORS refusal as the same opaque
 * `TypeError: Failed to fetch`, with no way to tell them apart from script. The two causes
 * worth naming are the ones a developer hits daily, so the message names both rather than
 * guessing which one it was.
 */
export class NetworkError extends Error {
  constructor(
    readonly url: string,
    cause: unknown,
  ) {
    super(
      `could not reach the API at ${url} — check that it is running and that this page's ` +
        `origin is listed in the API's WEB_ORIGINS`,
      { cause },
    );
    this.name = 'NetworkError';
  }
}

export interface ApiClientState {
  inFlight: number;
  queued: number;
  paused: boolean;
  /** Epoch ms until which requests are held after a 429, or null. */
  backoffUntil: number | null;
  /** The backend's own view of upstream health, or null before the first status read. */
  upstream: UpstreamStatusResponse | null;
}

export type ApiClientListener = (state: ApiClientState) => void;

/**
 * Bounds how many requests are in flight and applies the backoff the API asks for.
 *
 * This is deliberately not a weight budget any more. The Binance weight ceiling is enforced
 * server-side across every client, so a browser accounting for it locally would be
 * duplicating a limit it cannot see the whole of. What is left is the client's own share of
 * the per-address rate limit: bounded concurrency, a token bucket paced just under that
 * limit so a sweep does not trip it, and honouring `Retry-After` when it trips anyway.
 */
export class RequestGate {
  private inFlight = 0;
  private waiters: Array<{ release: () => void; cost: number }> = [];
  private backoffUntil: number | null = null;
  private paused = false;
  private timer: ReturnType<typeof setTimeout> | null = null;
  private listeners = new Set<ApiClientListener>();
  private upstream: UpstreamStatusResponse | null = null;
  private tokens: number;
  private lastRefill: number;

  constructor(
    private readonly maxConcurrent: number = MAX_CONCURRENT_REQUESTS,
    private readonly now: () => number = () => Date.now(),
    private readonly ratePerSecond: number = REQUESTS_PER_SECOND,
    private readonly burst: number = REQUEST_BURST,
  ) {
    this.tokens = burst;
    this.lastRefill = now();
  }

  subscribe(listener: ApiClientListener): () => void {
    this.listeners.add(listener);
    listener(this.state());
    return () => {
      this.listeners.delete(listener);
    };
  }

  state(): ApiClientState {
    return {
      inFlight: this.inFlight,
      queued: this.waiters.length,
      paused: this.paused,
      backoffUntil: this.backoffUntil,
      upstream: this.upstream,
    };
  }

  /** Records the backend's status so the UI can show a degraded-data notice. */
  setUpstream(status: UpstreamStatusResponse | null): void {
    this.upstream = status;
    this.emit();
  }

  pause(): void {
    this.paused = true;
    this.clearTimer();
    this.emit();
  }

  resume(): void {
    this.paused = false;
    this.pump();
  }

  isPaused(): boolean {
    return this.paused;
  }

  /** Holds every request for at least `ms`, used when the API answers 429. */
  backoff(ms: number): void {
    if (ms <= 0) return;
    const until = this.now() + ms;
    this.backoffUntil = Math.max(this.backoffUntil ?? 0, until);
    this.scheduleWake();
    this.emit();
  }

  private refill(): void {
    const now = this.now();
    const elapsedSeconds = Math.max(0, now - this.lastRefill) / 1000;
    this.tokens = Math.min(this.burst, this.tokens + elapsedSeconds * this.ratePerSecond);
    this.lastRefill = now;
  }

  /** A request costing more than the burst could never start, so it is charged the burst. */
  private clampCost(cost: number): number {
    return Math.min(Math.max(1, cost), this.burst);
  }

  private canStart(cost: number): boolean {
    if (this.paused) return false;
    if (this.inFlight >= this.maxConcurrent) return false;
    if (this.backoffUntil !== null && this.now() < this.backoffUntil) return false;
    this.refill();
    return this.tokens >= cost;
  }

  private start(cost: number): void {
    this.inFlight += 1;
    this.tokens -= cost;
  }

  /** Milliseconds until the backoff ends and the next request's tokens are available. */
  private nextStartDelay(cost: number): number {
    const backoff = this.backoffUntil === null ? 0 : this.backoffUntil - this.now();
    this.refill();
    const token =
      this.tokens >= cost ? 0 : Math.ceil(((cost - this.tokens) / this.ratePerSecond) * 1000);
    return Math.max(backoff, token);
  }

  private clearTimer(): void {
    if (this.timer !== null) {
      clearTimeout(this.timer);
      this.timer = null;
    }
  }

  private scheduleWake(): void {
    if (this.waiters.length === 0 || this.paused) return;

    // Zero means only concurrency is holding the queue, and a finishing request pumps it.
    const delay = this.nextStartDelay(this.waiters[0]!.cost);
    if (delay <= 0) return;

    this.clearTimer();
    this.timer = setTimeout(() => {
      this.timer = null;
      this.pump();
    }, delay);
  }

  private pump(): void {
    while (this.waiters.length > 0 && this.canStart(this.waiters[0]!.cost)) {
      const { release, cost } = this.waiters.shift()!;
      this.start(cost);
      release();
    }
    this.clearTimer();
    this.scheduleWake();
    this.emit();
  }

  private emit(): void {
    if (this.listeners.size === 0) return;
    const snapshot = this.state();
    for (const listener of this.listeners) listener(snapshot);
  }

  private acquire(cost: number): Promise<void> {
    // Queue behind existing waiters even when there is room, so the gate stays FIFO and a
    // steady trickle cannot starve a request that has been waiting.
    if (this.waiters.length === 0 && this.canStart(cost)) {
      this.start(cost);
      this.emit();
      return Promise.resolve();
    }
    return new Promise<void>((resolve) => {
      this.waiters.push({ release: resolve, cost });
      this.scheduleWake();
      this.emit();
    });
  }

  /**
   * Runs `task` once there is room for it. `cost` is how many of the API's rate-limit units
   * the request spends (a batch read is charged per ten symbols), so the client's pace
   * tracks what the server counts rather than the number of requests.
   */
  async schedule<T>(task: () => Promise<T>, cost = 1): Promise<T> {
    await this.acquire(this.clampCost(cost));
    try {
      return await task();
    } finally {
      this.inFlight -= 1;
      this.pump();
    }
  }
}

/** Exponential backoff for a transient failure with no `Retry-After`: 500ms, 1s, 2s. */
export function retryDelayMs(attempt: number): number {
  return 500 * 2 ** attempt;
}

function shouldRetry(error: unknown, attempt: number): boolean {
  if (attempt >= REQUEST_MAX_RETRIES - 1) return false;
  // An ApiError that is not transient is a request the backend will reject identically
  // every time — an unknown symbol, an unsupported timeframe — so retrying only costs the
  // caller's rate-limit allowance.
  if (error instanceof ApiError) return error.isTransient;
  return true; // network-level failure
}

/**
 * How a client obtains a session token.
 *
 * Passed in rather than imported so these modules stay free of React and of Clerk: the token
 * source is `useAuth().getToken` in the app, and a plain function in a test.
 */
export type TokenSource = () => Promise<string | null>;

/**
 * Attaches the session token when there is one.
 *
 * Market data is public on a developer's machine and behind a session in production
 * (`REQUIRE_AUTH` on the API), so the client sends a token whenever it can get one rather
 * than branching on which deployment it is talking to. A signed-out browser against a
 * gated API gets a 401 it can act on; against an open one, the absent header changes
 * nothing.
 */
async function withAuthorization(
  getToken: TokenSource | undefined,
  headers: Record<string, string>,
): Promise<Record<string, string>> {
  if (!getToken) return headers;

  // Fetched per request rather than cached: Clerk rotates the session token, and a stale
  // one is rejected exactly like a forged one.
  const token = await getToken();
  return token ? { ...headers, authorization: `Bearer ${token}` } : headers;
}

/**
 * Symbols per rate-limit unit on the batch route. Mirrors the API's batch cost
 * (`ceil(symbols / 10)`), so the gate paces a batch by what the server will charge for it.
 */
const BATCH_SYMBOLS_PER_COST_UNIT = 10;

export interface MarketDataClientOptions {
  baseUrl?: string;
  gate?: RequestGate;
  fetchImpl?: typeof fetch;
  now?: () => number;
  sleep?: (ms: number) => Promise<void>;
  /** Omit when the API serves market data publicly; supply it when it does not. */
  getToken?: TokenSource;
}

/**
 * Reads market data from the Go API.
 *
 * The browser no longer talks to Binance at all: universe discovery, the closed-candle
 * cache, and the exchange's rate budget are all server-side, so a hundred open tabs cost
 * the exchange what one costs. Scanning stays here — the classification runs against the
 * candles this fetches, so a settings change still recomputes without a round trip.
 */
export class MarketDataClient {
  /** Named `queue` so the scan engine's pause and resume path is unchanged. */
  readonly queue: RequestGate;

  private readonly baseUrl: string;
  private readonly fetchImpl: typeof fetch;
  private readonly now: () => number;
  private readonly sleep: (ms: number) => Promise<void>;
  private readonly getToken?: TokenSource;
  /** Set once the API answers the batch route with 404, so the session stops asking. */
  private batchUnsupported = false;

  constructor(options: MarketDataClientOptions = {}) {
    this.baseUrl = (options.baseUrl ?? API_BASE_URL).replace(/\/$/, '');
    this.queue = options.gate ?? new RequestGate();
    this.fetchImpl = options.fetchImpl ?? globalThis.fetch.bind(globalThis);
    this.now = options.now ?? (() => Date.now());
    this.sleep = options.sleep ?? ((ms) => new Promise((r) => setTimeout(r, ms)));
    this.getToken = options.getToken;
  }

  private async request<T>(path: string, cost = 1): Promise<T> {
    let lastError: unknown;

    for (let attempt = 0; attempt < REQUEST_MAX_RETRIES; attempt++) {
      try {
        return await this.queue.schedule(async () => {
          const url = `${this.baseUrl}${path}`;
          const headers = await withAuthorization(this.getToken, {
            accept: 'application/json',
          });

          let response: Response;
          try {
            response = await this.fetchImpl(url, { headers });
          } catch (cause) {
            throw new NetworkError(url, cause);
          }

          if (response.ok) return (await response.json()) as T;

          const error = await toApiError(response);
          if (response.status === 429) {
            // The backend states how long to wait; the exponential fallback covers a
            // proxy that stripped the header.
            const header = response.headers.get('retry-after');
            const retryAfterMs = header ? Number(header) * 1000 : retryDelayMs(attempt);
            this.queue.backoff(retryAfterMs);
          }
          throw error;
        }, cost);
      } catch (error) {
        lastError = error;
        if (!shouldRetry(error, attempt)) break;
        await this.sleep(retryAfterMsFor(error, attempt));
      }
    }

    throw lastError;
  }

  /**
   * The universe comes from the backend's stored snapshot, already filtered and sorted
   * highest-volume first. The volume floor is still applied per user, because it is a
   * setting rather than a property of the market.
   */
  async fetchUniverse(options: { minQuoteVolume24h: number }): Promise<SymbolInfo[]> {
    const query = new URLSearchParams({
      minQuoteVolume: String(options.minQuoteVolume24h),
    });
    const response = await this.request<UniverseResponse>(`/v1/universe?${query}`);
    return response.symbols;
  }

  async fetchKlines(symbol: string, timeframe: Timeframe): Promise<Candle[]> {
    // Validated here so an unsupported timeframe never becomes a request.
    timeframeMeta(timeframe);

    const query = new URLSearchParams({ symbol, timeframe });
    const response = await this.request<KlinesResponse>(`/v1/klines?${query}`);
    return response.candles;
  }

  /** `GET /v1/futures/klines`: the USDⓈ-M perpetual's closed candles, in the spot shape. */
  async fetchFuturesKlines(symbol: string, timeframe: Timeframe): Promise<Candle[]> {
    timeframeMeta(timeframe);

    const query = new URLSearchParams({ symbol, timeframe });
    const response = await this.request<KlinesResponse>(`/v1/futures/klines?${query}`);
    return response.candles;
  }

  /**
   * Reads up to `KLINES_BATCH_SIZE` series of one timeframe in a single request.
   *
   * Symbols go out as repeated `symbol` params rather than a comma-joined list: the API
   * treats a comma as a legal symbol character, so a joined list would be ambiguous.
   *
   * Resolves to null when the API has no batch route — an API deployed before this web
   * build — so the caller can fall back to single reads. The 404 is remembered for the
   * session rather than paid for again on every sweep.
   */
  async fetchKlinesBatch(
    timeframe: Timeframe,
    symbols: readonly string[],
  ): Promise<KlinesBatchResponse | null> {
    timeframeMeta(timeframe);
    if (this.batchUnsupported) return null;
    if (symbols.length === 0) return { timeframe, series: [], errors: [] };

    const query = new URLSearchParams({ timeframe });
    for (const symbol of symbols) query.append('symbol', symbol);

    try {
      return await this.request<KlinesBatchResponse>(
        `/v1/klines/batch?${query}`,
        Math.ceil(symbols.length / BATCH_SYMBOLS_PER_COST_UNIT),
      );
    } catch (error) {
      if (error instanceof ApiError && error.status === 404) {
        this.batchUnsupported = true;
        return null;
      }
      throw error;
    }
  }

  /** Upstream health, for the degraded-data notice. Also records it on the gate. */
  async fetchStatus(): Promise<UpstreamStatusResponse> {
    const status = await this.request<UpstreamStatusResponse>('/v1/status');
    this.queue.setUpstream(status);
    return status;
  }

  /** Exposed for tests that need to assert on the client's own clock. */
  currentTime(): number {
    return this.now();
  }
}

function retryAfterMsFor(error: unknown, attempt: number): number {
  if (error instanceof ApiError && typeof error.details?.retry_after_seconds === 'number') {
    return error.details.retry_after_seconds * 1000;
  }
  return retryDelayMs(attempt);
}

/**
 * Turns a failing response into an ApiError.
 *
 * A body that is not the envelope is treated as a missing one rather than as a parse
 * failure: a proxy or a gateway can answer before the API does, and losing the status code
 * to a JSON error would make that indistinguishable from a bug in the API.
 */
async function toApiError(response: Response): Promise<ApiError> {
  let code = 'http_error';
  let message = `request failed: ${response.status}`;
  let details: Record<string, unknown> | undefined;

  try {
    const body = (await response.json()) as ApiErrorResponse;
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
