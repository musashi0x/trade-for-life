import { describe, it, expect, vi } from 'vitest';
import type { MarketStreamEvent } from '@trade-for-life/contracts';
import { ApiError } from '@/lib/api/marketData';
import {
  SseParser,
  backoffDelayMs,
  FUTURES_MARKET_STREAM_PATH,
  openMarketStream,
  parseMarketEvent,
  type MarketStreamConnectionState,
} from './marketStream';

const BASE = 'https://api.test';
const encoder = new TextEncoder();

describe('SseParser', () => {
  it('dispatches named events and ignores comments', () => {
    const parser = new SseParser();
    const messages = parser.push(
      ': ping\n\nevent: depth\ndata: {"lastUpdateId":1}\n\nevent: trades\ndata: {"a":1}\n\n',
    );
    expect(messages).toEqual([
      { event: 'depth', data: '{"lastUpdateId":1}' },
      { event: 'trades', data: '{"a":1}' },
    ]);
  });

  it('joins multi-line data and defaults the event name', () => {
    const parser = new SseParser();
    expect(parser.push('data: first\ndata:second\ndata\n\n')).toEqual([
      { event: 'message', data: 'first\nsecond\n' },
    ]);
  });

  it('reassembles lines split across chunks, including a CRLF split in two', () => {
    const parser = new SseParser();
    const text = 'event: kline\r\ndata: {"close":"1.5"}\r\n\r\nevent: status\rdata: {}\r\r';
    const out = [];
    for (const chunk of [text.slice(0, 5), text.slice(5, 13), text.slice(13, 32), text.slice(32)]) {
      out.push(...parser.push(chunk));
    }
    // A trailing CR is held until the next byte shows it is not half of a CRLF; the next
    // ping settles it.
    out.push(...parser.push(': ping\r\n'));
    // Every split point must be safe; CR-only line endings count too.
    expect(out).toEqual([
      { event: 'kline', data: '{"close":"1.5"}' },
      { event: 'status', data: '{}' },
    ]);
  });

  it('does not treat a lone trailing CR as a blank line before the LF arrives', () => {
    const parser = new SseParser();
    expect(parser.push('data: x\r')).toEqual([]);
    expect(parser.push('\n')).toEqual([]);
    expect(parser.push('\n')).toEqual([{ event: 'message', data: 'x' }]);
  });

  it('strips a leading byte-order mark and keeps ids', () => {
    const parser = new SseParser();
    expect(parser.push('﻿id: 7\nevent: ticker\ndata: {}\n\n')).toEqual([
      { event: 'ticker', data: '{}', id: '7' },
    ]);
  });

  it('drops blocks without data and ignores unknown fields', () => {
    const parser = new SseParser();
    expect(parser.push('event: depth\n\nretry: 10\nfoo: bar\n\n')).toEqual([]);
  });
});

describe('parseMarketEvent', () => {
  it('types known events', () => {
    expect(
      parseMarketEvent({
        event: 'status',
        data: '{"symbol":"BTCUSDT","state":"stale","lastUpdate":null}',
      }),
    ).toEqual({
      type: 'status',
      data: { symbol: 'BTCUSDT', state: 'stale', lastUpdate: null },
    });
  });

  it('ignores unknown events and malformed data', () => {
    expect(parseMarketEvent({ event: 'bookTicker', data: '{}' })).toBeNull();
    expect(parseMarketEvent({ event: 'depth', data: 'not json' })).toBeNull();
    expect(parseMarketEvent({ event: 'depth', data: '[1,2]' })).toBeNull();
    expect(parseMarketEvent({ event: 'depth', data: 'null' })).toBeNull();
  });
});

describe('backoffDelayMs', () => {
  it('grows exponentially within jitter bounds and caps', () => {
    expect(backoffDelayMs(0, () => 0)).toBe(500);
    expect(backoffDelayMs(0, () => 1)).toBe(1_000);
    expect(backoffDelayMs(3, () => 0)).toBe(4_000);
    expect(backoffDelayMs(3, () => 1)).toBe(8_000);
    expect(backoffDelayMs(20, () => 1)).toBe(30_000);
    expect(backoffDelayMs(20, () => 0)).toBe(15_000);
    expect(backoffDelayMs(1_000, () => 0.5)).toBe(22_500);
  });
});

/**
 * A scripted SSE response. `chunks` are written in order; with `keepOpen` the body then stays
 * open until the request's signal aborts, the way a real fetch body errors on abort.
 */
function sseResponse(
  chunks: string[],
  signal: AbortSignal | undefined,
  keepOpen = false,
): Response {
  const body = new ReadableStream<Uint8Array>({
    start(controller) {
      for (const chunk of chunks) controller.enqueue(encoder.encode(chunk));
      if (!keepOpen) {
        controller.close();
        return;
      }
      const fail = () => {
        try {
          controller.error(signal?.reason ?? new Error('aborted'));
        } catch {
          // Already closed.
        }
      };
      if (signal?.aborted) fail();
      else signal?.addEventListener('abort', fail, { once: true });
    },
  });
  return new Response(body, { status: 200, headers: { 'content-type': 'text/event-stream' } });
}

function errorResponse(
  status: number,
  code: string,
  headers: Record<string, string> = {},
): Response {
  return new Response(JSON.stringify({ error: { code, message: code } }), {
    status,
    headers: { 'content-type': 'application/json', ...headers },
  });
}

const SNAPSHOT = [
  'event: ticker\ndata: {"symbol":"ETHUSDT","last":"2100","eventTime":1}\n\n',
  'event: depth\ndata: {"symbol":"ETHUSDT","lastUpdateId":7,"bids":[],"asks":[],"time":1}\n\n',
  'event: trades\ndata: {"symbol":"ETHUSDT","snapshot":true,"trades":[]}\n\n',
  'event: kline\ndata: {"symbol":"ETHUSDT","interval":"1h","closed":false}\n\n',
];

interface Harness {
  events: MarketStreamEvent[];
  states: MarketStreamConnectionState[];
  sleeps: number[];
  tokens: number;
}

function harness() {
  const h: Harness = { events: [], states: [], sleeps: [], tokens: 0 };
  return {
    h,
    options: {
      symbol: 'ETHUSDT',
      interval: '1h' as const,
      baseUrl: BASE,
      getToken: async () => `token-${++h.tokens}`,
      onEvent: (event: MarketStreamEvent) => h.events.push(event),
      onStateChange: (state: MarketStreamConnectionState) => h.states.push(state),
      random: () => 0.5,
      // Resolves at once so retries run straight through; records the requested delays.
      sleep: async (ms: number) => {
        h.sleeps.push(ms);
      },
    },
  };
}

describe('openMarketStream', () => {
  it('delivers the snapshot then live events, in order, with a bearer token', async () => {
    const { h, options } = harness();
    const fetchImpl = vi.fn(async (_url: string | URL | Request, init?: RequestInit) =>
      sseResponse(
        [
          ...SNAPSHOT,
          ': ping\n\n',
          'event: status\ndata: {"symbol":"ETHUSDT","state":"live","lastUpdate":5}\n\n',
        ],
        init?.signal ?? undefined,
        true,
      ),
    );
    const stream = openMarketStream({ ...options, fetchImpl });

    await vi.waitFor(() => expect(h.events).toHaveLength(5));
    expect(h.events.map((e) => e.type)).toEqual(['ticker', 'depth', 'trades', 'kline', 'status']);

    const [url, init] = fetchImpl.mock.calls[0]!;
    expect(url).toBe(`${BASE}/v1/market/stream?symbol=ETHUSDT&interval=1h`);
    const headers = new Headers(init?.headers);
    expect(headers.get('authorization')).toBe('Bearer token-1');
    expect(headers.get('accept')).toBe('text/event-stream');
    expect(h.states.at(-1)).toEqual({ phase: 'open', attempt: 0 });

    stream.close();
    await stream.done;
    expect(h.states.at(-1)?.phase).toBe('closed');
    expect(fetchImpl).toHaveBeenCalledTimes(1);
  });

  it('opens the futures route when given its path', async () => {
    const { options } = harness();
    const fetchImpl = vi.fn(async (_url: string | URL | Request, init?: RequestInit) =>
      sseResponse(SNAPSHOT, init?.signal ?? undefined, true),
    );
    const stream = openMarketStream({ ...options, fetchImpl, path: FUTURES_MARKET_STREAM_PATH });

    await vi.waitFor(() => expect(fetchImpl).toHaveBeenCalled());
    expect(fetchImpl.mock.calls[0]![0]).toBe(`${BASE}/v1/futures/market/stream?symbol=ETHUSDT&interval=1h`);

    stream.close();
    await stream.done;
  });

  it('reconnects when the server ends the stream, with a fresh token each attempt', async () => {
    const { h, options } = harness();
    let calls = 0;
    const fetchImpl = vi.fn(async (_url: string | URL | Request, init?: RequestInit) => {
      calls++;
      // The first stream ends after its snapshot; the second stays open.
      return sseResponse(SNAPSHOT, init?.signal ?? undefined, calls > 1);
    });
    const stream = openMarketStream({ ...options, fetchImpl });

    await vi.waitFor(() => expect(fetchImpl).toHaveBeenCalledTimes(2));
    const tokens = fetchImpl.mock.calls.map(([, init]) =>
      new Headers(init?.headers).get('authorization'),
    );
    expect(tokens).toEqual(['Bearer token-1', 'Bearer token-2']);
    // The ended stream had delivered events, so the retry starts from the shortest backoff.
    expect(h.sleeps).toEqual([backoffDelayMs(0, () => 0.5)]);

    stream.close();
    await stream.done;
  });

  it('backs off exponentially across failed attempts', async () => {
    const { h, options } = harness();
    let calls = 0;
    const fetchImpl = vi.fn(async (_url: string | URL | Request, init?: RequestInit) => {
      calls++;
      if (calls <= 3) return errorResponse(503, 'service_unavailable');
      return sseResponse(SNAPSHOT, init?.signal ?? undefined, true);
    });
    const stream = openMarketStream({ ...options, fetchImpl });

    await vi.waitFor(() => expect(h.events.length).toBeGreaterThan(0));
    expect(h.sleeps).toEqual([0, 1, 2].map((attempt) => backoffDelayMs(attempt, () => 0.5)));
    const retrying = h.states.filter((s) => s.phase === 'retrying');
    expect(retrying.map((s) => s.attempt)).toEqual([1, 2, 3]);
    expect(retrying[0]?.error).toBeInstanceOf(ApiError);
    expect((retrying[0]?.error as ApiError).status).toBe(503);

    stream.close();
    await stream.done;
  });

  it('honours Retry-After on 429', async () => {
    const { h, options } = harness();
    let calls = 0;
    const fetchImpl = vi.fn(async (_url: string | URL | Request, init?: RequestInit) => {
      calls++;
      if (calls === 1) return errorResponse(429, 'rate_limited', { 'retry-after': '7' });
      return sseResponse(SNAPSHOT, init?.signal ?? undefined, true);
    });
    const stream = openMarketStream({ ...options, fetchImpl });
    await vi.waitFor(() => expect(fetchImpl).toHaveBeenCalledTimes(2));
    expect(h.sleeps).toEqual([7_000]);
    stream.close();
    await stream.done;
  });

  it.each([
    [400, 'bad_request'],
    [404, 'not_found'],
  ])('stops for good on %i', async (status, code) => {
    const { h, options } = harness();
    const fetchImpl = vi.fn(async () => errorResponse(status, code));
    const stream = openMarketStream({ ...options, fetchImpl });
    await stream.done;

    expect(fetchImpl).toHaveBeenCalledTimes(1);
    const last = h.states.at(-1);
    expect(last?.phase).toBe('closed');
    expect((last?.error as ApiError).code).toBe(code);
    expect(h.sleeps).toEqual([]);
  });

  it('retries a 401 with a fresh token rather than giving up', async () => {
    const { options } = harness();
    let calls = 0;
    const fetchImpl = vi.fn(async (_url: string | URL | Request, init?: RequestInit) => {
      calls++;
      if (calls === 1) return errorResponse(401, 'unauthorized');
      return sseResponse(SNAPSHOT, init?.signal ?? undefined, true);
    });
    const stream = openMarketStream({ ...options, fetchImpl });
    await vi.waitFor(() => expect(fetchImpl).toHaveBeenCalledTimes(2));
    expect(new Headers(fetchImpl.mock.calls[1]![1]?.headers).get('authorization')).toBe(
      'Bearer token-2',
    );
    stream.close();
    await stream.done;
  });

  it('sends no Authorization header without a session', async () => {
    const { options } = harness();
    const fetchImpl = vi.fn(async (_url: string | URL | Request, init?: RequestInit) =>
      sseResponse(SNAPSHOT, init?.signal ?? undefined, true),
    );
    const stream = openMarketStream({ ...options, getToken: async () => null, fetchImpl });
    await vi.waitFor(() => expect(fetchImpl).toHaveBeenCalled());
    expect(new Headers(fetchImpl.mock.calls[0]![1]?.headers).has('authorization')).toBe(false);
    stream.close();
    await stream.done;
  });

  it('treats a silent connection as dead and reconnects', async () => {
    const { h, options } = harness();
    const fetchImpl = vi.fn(async (_url: string | URL | Request, init?: RequestInit) =>
      sseResponse([], init?.signal ?? undefined, true),
    );
    const stream = openMarketStream({ ...options, fetchImpl, idleTimeoutMs: 20 });

    await vi.waitFor(() => expect(fetchImpl.mock.calls.length).toBeGreaterThanOrEqual(2));
    const retry = h.states.find((s) => s.phase === 'retrying');
    expect((retry?.error as Error).name).toBe('IdleTimeoutError');
    stream.close();
    await stream.done;
  });

  it('aborts the open request when closed, and via an external signal', async () => {
    const { options } = harness();
    let requestSignal: AbortSignal | undefined;
    const fetchImpl = vi.fn(async (_url: string | URL | Request, init?: RequestInit) => {
      requestSignal = init?.signal ?? undefined;
      return sseResponse(SNAPSHOT, requestSignal, true);
    });
    const external = new AbortController();
    const stream = openMarketStream({ ...options, fetchImpl, signal: external.signal });
    await vi.waitFor(() => expect(requestSignal).toBeDefined());

    external.abort();
    await stream.done;
    expect(requestSignal?.aborted).toBe(true);
    expect(fetchImpl).toHaveBeenCalledTimes(1);
  });

  it('keeps streaming when a consumer throws', async () => {
    const { h, options } = harness();
    const thrown: unknown[] = [];
    const onUnhandled = (error: unknown) => thrown.push(error);
    process.on('uncaughtException', onUnhandled);
    try {
      const fetchImpl = vi.fn(async (_url: string | URL | Request, init?: RequestInit) =>
        sseResponse(SNAPSHOT, init?.signal ?? undefined, true),
      );
      const stream = openMarketStream({
        ...options,
        fetchImpl,
        onEvent: (event) => {
          h.events.push(event);
          if (event.type === 'ticker') throw new Error('consumer bug');
        },
      });
      await vi.waitFor(() => expect(h.events).toHaveLength(4));
      expect(fetchImpl).toHaveBeenCalledTimes(1);
      await vi.waitFor(() => expect(thrown).toHaveLength(1));
      stream.close();
      await stream.done;
    } finally {
      process.off('uncaughtException', onUnhandled);
    }
  });
});
