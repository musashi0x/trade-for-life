import type {
  ApiErrorResponse,
  MarketStreamEvent,
  MarketStreamEventType,
  Timeframe,
} from '@trade-for-life/contracts';
import { API_BASE_URL, ApiError, type TokenSource } from '@/lib/api/marketData';

/**
 * Client for the live market stream (`GET /v1/market/stream`), the backend's server-sent
 * events for one symbol: 24h ticker, order book, trades and the forming candle.
 *
 * It reads the stream with `fetch` and a `ReadableStream` rather than `EventSource`, because
 * `EventSource` cannot send an `Authorization` header and the API requires a session in
 * production. That also means reconnecting is this module's job: every attempt asks
 * `getToken()` afresh (Clerk rotates session tokens, and a stale one is refused like a forged
 * one), and attempts back off exponentially with jitter. The server sends a snapshot on every
 * connect, so a reconnect resumes without gaps a consumer has to repair.
 *
 * Pure module: no React, no DOM. The hook layer owns lifecycles.
 */

/** No byte for this long means the connection is dead; the server pings every 15 seconds. */
export const DEFAULT_IDLE_TIMEOUT_MS = 45_000;
/** First retry delay ceiling; doubles per attempt. */
export const DEFAULT_BACKOFF_BASE_MS = 1_000;
/** Retry delay ceiling. */
export const DEFAULT_BACKOFF_MAX_MS = 30_000;

/**
 * Statuses that will not change by retrying: a bad or ineligible symbol or interval (400), and
 * the route being absent because the stream is switched off (404).
 */
const TERMINAL_STATUSES = new Set([400, 403, 404]);

const EVENT_TYPES: ReadonlySet<MarketStreamEventType> = new Set([
  'ticker',
  'depth',
  'trades',
  'kline',
  'status',
]);

// ---------------------------------------------------------------------------------------------
// Server-sent events parsing
// ---------------------------------------------------------------------------------------------

/** One dispatched server-sent event. */
export interface SseMessage {
  event: string;
  data: string;
  id?: string;
}

/**
 * Incremental `text/event-stream` parser, following the WHATWG rules this stream needs:
 * `event`, `data` (multi-line, joined with `\n`) and `id` fields, comment lines, optional
 * single space after the colon, any of CR, LF or CRLF as the line ending (including a CRLF
 * split across chunks), and a leading byte-order mark. A block with no data is not
 * dispatched.
 */
export class SseParser {
  private buffer = '';
  private started = false;
  private eventName = '';
  private dataLines: string[] = [];
  private lastId: string | undefined;

  /** Feeds decoded text; returns the messages it completed. */
  push(chunk: string): SseMessage[] {
    if (!this.started) {
      if (chunk.length === 0) return [];
      this.started = true;
      if (chunk.charCodeAt(0) === 0xfeff) chunk = chunk.slice(1);
    }
    this.buffer += chunk;

    const messages: SseMessage[] = [];
    let start = 0;
    for (;;) {
      let end = start;
      while (end < this.buffer.length) {
        const c = this.buffer.charCodeAt(end);
        if (c === 0x0a || c === 0x0d) break;
        end++;
      }
      if (end >= this.buffer.length) break; // No complete line yet.
      // A CR at the very end may be the first half of a CRLF; wait for the next chunk.
      if (this.buffer.charCodeAt(end) === 0x0d && end + 1 === this.buffer.length) break;

      const line = this.buffer.slice(start, end);
      const crlf = this.buffer.charCodeAt(end) === 0x0d && this.buffer.charCodeAt(end + 1) === 0x0a;
      start = end + (crlf ? 2 : 1);

      const message = this.line(line);
      if (message) messages.push(message);
    }
    this.buffer = this.buffer.slice(start);
    return messages;
  }

  private line(line: string): SseMessage | null {
    if (line === '') return this.dispatch();
    if (line.startsWith(':')) return null; // Comment: a heartbeat, nothing to deliver.

    const colon = line.indexOf(':');
    const field = colon === -1 ? line : line.slice(0, colon);
    let value = colon === -1 ? '' : line.slice(colon + 1);
    if (value.startsWith(' ')) value = value.slice(1);

    switch (field) {
      case 'event':
        this.eventName = value;
        break;
      case 'data':
        this.dataLines.push(value);
        break;
      case 'id':
        if (!value.includes('\0')) this.lastId = value;
        break;
      default:
        // `retry` and unknown fields: reconnect timing is this client's decision.
        break;
    }
    return null;
  }

  private dispatch(): SseMessage | null {
    const name = this.eventName;
    const data = this.dataLines;
    this.eventName = '';
    this.dataLines = [];
    if (data.length === 0) return null;
    const message: SseMessage = { event: name || 'message', data: data.join('\n') };
    if (this.lastId !== undefined) message.id = this.lastId;
    return message;
  }
}

/**
 * Turns a parsed message into a typed stream event, or null for an event this client does not
 * know (a newer server) or data that is not a JSON object.
 */
export function parseMarketEvent(message: SseMessage): MarketStreamEvent | null {
  if (!EVENT_TYPES.has(message.event as MarketStreamEventType)) return null;
  let data: unknown;
  try {
    data = JSON.parse(message.data);
  } catch {
    return null;
  }
  if (typeof data !== 'object' || data === null || Array.isArray(data)) return null;
  return { type: message.event, data } as MarketStreamEvent;
}

// ---------------------------------------------------------------------------------------------
// Reconnecting client
// ---------------------------------------------------------------------------------------------

/**
 * Delay before reconnect attempt `attempt` (0-based): exponential up to `maxMs`, with "equal
 * jitter" — half the ceiling fixed, half random — so a server restart does not bring every
 * browser back in the same instant, while no retry comes back absurdly early.
 */
export function backoffDelayMs(
  attempt: number,
  random: () => number = Math.random,
  baseMs: number = DEFAULT_BACKOFF_BASE_MS,
  maxMs: number = DEFAULT_BACKOFF_MAX_MS,
): number {
  const ceiling = Math.min(maxMs, baseMs * 2 ** Math.min(Math.max(attempt, 0), 30));
  return Math.round(ceiling / 2 + (random() * ceiling) / 2);
}

export type MarketStreamPhase = 'connecting' | 'open' | 'retrying' | 'closed';

/** Connection state, for showing "live", "reconnecting" or "off" in the UI. */
export interface MarketStreamConnectionState {
  phase: MarketStreamPhase;
  /** Consecutive failed attempts so far; 0 while healthy. */
  attempt: number;
  /** While `retrying`: how long until the next attempt. */
  retryInMs?: number;
  /** The failure behind `retrying`, or behind `closed` when the server refused for good. */
  error?: unknown;
}

/** The spot market stream route. */
export const MARKET_STREAM_PATH = '/v1/market/stream';
/** The USDⓈ-M futures market stream route, same events and payloads as spot. */
export const FUTURES_MARKET_STREAM_PATH = '/v1/futures/market/stream';

export interface MarketStreamOptions {
  symbol: string;
  interval: Timeframe;
  /** Called before every attempt. Null sends no header (the API is open in development). */
  getToken: TokenSource;
  onEvent: (event: MarketStreamEvent) => void;
  onStateChange?: (state: MarketStreamConnectionState) => void;
  baseUrl?: string;
  /** The stream route; `/v1/futures/market/stream` serves USDⓈ-M perpetuals. */
  path?: string;
  fetchImpl?: typeof fetch;
  /** Aborting it closes the stream, like `close()`. */
  signal?: AbortSignal;
  idleTimeoutMs?: number;
  backoffBaseMs?: number;
  backoffMaxMs?: number;
  /** Injectable for tests. */
  random?: () => number;
  sleep?: (ms: number, signal: AbortSignal) => Promise<void>;
}

export interface MarketStreamHandle {
  /** Ends the stream and stops reconnecting. Safe to call more than once. */
  close(): void;
  /** Settles once the stream has stopped for good. */
  readonly done: Promise<void>;
}

class IdleTimeoutError extends Error {
  constructor(ms: number) {
    super(`no data from the market stream for ${ms}ms`);
    this.name = 'IdleTimeoutError';
  }
}

/** Opens the stream and keeps it open until closed or refused for good. */
export function openMarketStream(options: MarketStreamOptions): MarketStreamHandle {
  const controller = new AbortController();
  if (options.signal) {
    if (options.signal.aborted) controller.abort();
    else options.signal.addEventListener('abort', () => controller.abort(), { once: true });
  }
  const done = runStream(options, controller.signal);
  return {
    close: () => controller.abort(),
    done,
  };
}

async function runStream(options: MarketStreamOptions, signal: AbortSignal): Promise<void> {
  const baseUrl = (options.baseUrl ?? API_BASE_URL).replace(/\/$/, '');
  const fetchImpl = options.fetchImpl ?? globalThis.fetch.bind(globalThis);
  const sleep = options.sleep ?? abortableSleep;
  const random = options.random ?? Math.random;
  const idleTimeoutMs = options.idleTimeoutMs ?? DEFAULT_IDLE_TIMEOUT_MS;
  const url =
    `${baseUrl}${options.path ?? MARKET_STREAM_PATH}?symbol=${encodeURIComponent(options.symbol)}` +
    `&interval=${encodeURIComponent(options.interval)}`;
  const report = (state: MarketStreamConnectionState) => options.onStateChange?.(state);

  let attempt = 0;
  while (!signal.aborted) {
    report({ phase: 'connecting', attempt });

    // Set by readEvents as events arrive, so it survives the read ending in an error.
    const progress = { delivered: false };
    let retryAfterMs = 0;
    let failure: unknown;
    try {
      const token = await options.getToken();
      if (signal.aborted) break;

      const headers: Record<string, string> = { accept: 'text/event-stream' };
      if (token) headers.authorization = `Bearer ${token}`;

      const attemptController = new AbortController();
      const unlink = link(signal, attemptController);
      try {
        const response = await fetchImpl(url, {
          headers,
          signal: attemptController.signal,
          cache: 'no-store',
        });
        if (!response.ok) {
          const error = await toApiError(response);
          if (TERMINAL_STATUSES.has(response.status)) {
            report({ phase: 'closed', attempt, error });
            return;
          }
          if (response.status === 429) retryAfterMs = retryAfterHeaderMs(response);
          throw error;
        }
        if (!response.body) throw new Error('the market stream response has no body');

        report({ phase: 'open', attempt: 0 });
        await readEvents(
          response.body,
          attemptController,
          idleTimeoutMs,
          options.onEvent,
          progress,
        );
        // The server ended a healthy stream (a deploy, a proxy limit): reconnect.
        failure = new Error('the market stream ended');
      } finally {
        unlink();
        attemptController.abort();
      }
    } catch (error) {
      if (signal.aborted) break;
      failure = error;
    }

    // A stream that delivered events was healthy; its end starts a fresh backoff.
    if (progress.delivered) attempt = 0;
    const delay = Math.max(
      backoffDelayMs(attempt, random, options.backoffBaseMs, options.backoffMaxMs),
      retryAfterMs,
    );
    attempt++;
    report({ phase: 'retrying', attempt, retryInMs: delay, error: failure });
    await sleep(delay, signal);
  }
  report({ phase: 'closed', attempt: 0 });
}

/**
 * Reads events until the body ends, the attempt is aborted, or nothing arrives within the
 * idle timeout. Marks `progress.delivered` once any event reaches the consumer.
 */
async function readEvents(
  body: ReadableStream<Uint8Array>,
  attempt: AbortController,
  idleTimeoutMs: number,
  onEvent: (event: MarketStreamEvent) => void,
  progress: { delivered: boolean },
): Promise<void> {
  const reader = body.getReader();
  const decoder = new TextDecoder();
  const parser = new SseParser();

  let idle: ReturnType<typeof setTimeout> | undefined;
  const armIdle = () => {
    clearTimeout(idle);
    idle = setTimeout(() => {
      const error = new IdleTimeoutError(idleTimeoutMs);
      attempt.abort(error);
      // A fetch body errors on abort by itself; a body that does not is cancelled here.
      void reader.cancel(error).catch(() => {});
    }, idleTimeoutMs);
  };
  const onAbort = () => void reader.cancel(attempt.signal.reason).catch(() => {});
  attempt.signal.addEventListener('abort', onAbort, { once: true });

  armIdle();
  try {
    for (;;) {
      const { value, done } = await reader.read();
      if (done) break;
      if (attempt.signal.aborted) throw attempt.signal.reason;
      armIdle(); // Pings count: any byte proves the connection is alive.
      for (const message of parser.push(decoder.decode(value, { stream: true }))) {
        const event = parseMarketEvent(message);
        if (!event) continue;
        progress.delivered = true;
        deliver(onEvent, event);
      }
    }
    if (attempt.signal.aborted) throw attempt.signal.reason;
  } finally {
    clearTimeout(idle);
    attempt.signal.removeEventListener('abort', onAbort);
  }
}

/**
 * Hands an event to the consumer. A consumer that throws must not tear down and reconnect the
 * stream on every event, so its error is rethrown asynchronously, where the app's global error
 * reporting sees it, and the stream carries on.
 */
function deliver(onEvent: (event: MarketStreamEvent) => void, event: MarketStreamEvent): void {
  try {
    onEvent(event);
  } catch (error) {
    queueMicrotask(() => {
      throw error;
    });
  }
}

/** Aborts `child` when `parent` aborts; returns the unlink function. */
function link(parent: AbortSignal, child: AbortController): () => void {
  if (parent.aborted) {
    child.abort(parent.reason);
    return () => {};
  }
  const onAbort = () => child.abort(parent.reason);
  parent.addEventListener('abort', onAbort, { once: true });
  return () => parent.removeEventListener('abort', onAbort);
}

function abortableSleep(ms: number, signal: AbortSignal): Promise<void> {
  return new Promise((resolve) => {
    if (signal.aborted) return resolve();
    const timer = setTimeout(done, ms);
    function done() {
      clearTimeout(timer);
      signal.removeEventListener('abort', done);
      resolve();
    }
    signal.addEventListener('abort', done, { once: true });
  });
}

function retryAfterHeaderMs(response: Response): number {
  const seconds = Number(response.headers.get('retry-after'));
  return Number.isFinite(seconds) && seconds > 0 ? seconds * 1000 : 0;
}

/** Decodes the API's error envelope; a body that is not one still yields the status. */
async function toApiError(response: Response): Promise<ApiError> {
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
