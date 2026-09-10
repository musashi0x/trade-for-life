import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { ApiError, MarketDataClient, RequestGate } from './marketData';
import type { Candle } from '@/types';

const BASE = 'https://api.test';

function jsonResponse(body: unknown, init: ResponseInit = {}): Response {
  return new Response(JSON.stringify(body), {
    status: 200,
    headers: { 'content-type': 'application/json' },
    ...init,
  });
}

function errorResponse(
  status: number,
  code: string,
  message: string,
  details?: Record<string, unknown>,
  headers?: Record<string, string>,
): Response {
  return new Response(JSON.stringify({ error: { code, message, details } }), {
    status,
    headers: { 'content-type': 'application/json', ...headers },
  });
}

function candle(openTime: number): Candle {
  return {
    openTime,
    open: 100,
    high: 101,
    low: 99,
    close: 100,
    volume: 10,
    closeTime: openTime + 3_599_999,
  };
}

/** A client whose sleeps resolve immediately, so retry paths do not cost wall-clock time. */
function newClient(fetchImpl: typeof fetch) {
  return new MarketDataClient({
    baseUrl: BASE,
    fetchImpl,
    sleep: async () => {},
  });
}

describe('MarketDataClient', () => {
  afterEach(() => vi.restoreAllMocks());

  it('reads the universe from the backend snapshot, never from Binance', async () => {
    const fetchImpl = vi.fn(async (input: RequestInfo | URL) => {
      expect(String(input)).toBe(`${BASE}/v1/universe?minQuoteVolume=100000`);
      return jsonResponse({
        symbols: [
          {
            symbol: 'BTCUSDT',
            baseAsset: 'BTC',
            quoteAsset: 'USDT',
            quoteVolume24h: 5e8,
            lastPrice: 62000,
            priceChangePercent24h: 1.2,
          },
        ],
        count: 1,
        updatedAt: '2026-08-03T00:00:00Z',
      });
    }) as unknown as typeof fetch;

    const universe = await newClient(fetchImpl).fetchUniverse({ minQuoteVolume24h: 100_000 });

    expect(universe).toHaveLength(1);
    expect(universe[0]!.symbol).toBe('BTCUSDT');
    // The whole point of the switch: no request leaves for an exchange host.
    for (const call of (fetchImpl as unknown as ReturnType<typeof vi.fn>).mock.calls) {
      expect(String(call[0])).not.toContain('binance.com');
    }
  });

  it('requests klines by symbol and timeframe and returns the candles', async () => {
    const fetchImpl = vi.fn(async (input: RequestInfo | URL) => {
      expect(String(input)).toBe(`${BASE}/v1/klines?symbol=BTCUSDT&timeframe=1h`);
      return jsonResponse({
        symbol: 'BTCUSDT',
        timeframe: '1h',
        candles: [candle(0), candle(3_600_000)],
        cached: true,
      });
    }) as unknown as typeof fetch;

    const candles = await newClient(fetchImpl).fetchKlines('BTCUSDT', '1h');

    expect(candles).toHaveLength(2);
    expect(candles[1]!.openTime).toBe(3_600_000);
  });

  it('rejects an unsupported timeframe before issuing a request', async () => {
    const fetchImpl = vi.fn() as unknown as typeof fetch;
    const client = newClient(fetchImpl);

    await expect(
      client.fetchKlines('BTCUSDT', '3m' as unknown as '1h'),
    ).rejects.toThrow();
    expect(fetchImpl).not.toHaveBeenCalled();
  });

  it('surfaces the error envelope as an ApiError', async () => {
    const fetchImpl = vi.fn(async () =>
      errorResponse(404, 'not_found', 'unknown or ineligible symbol', { symbol: 'ZZZUSDT' }),
    ) as unknown as typeof fetch;

    const error = await newClient(fetchImpl)
      .fetchKlines('ZZZUSDT', '1h')
      .catch((e: unknown) => e);

    expect(error).toBeInstanceOf(ApiError);
    expect((error as ApiError).status).toBe(404);
    expect((error as ApiError).code).toBe('not_found');
    expect((error as ApiError).details?.symbol).toBe('ZZZUSDT');
  });

  // A 404 or a 400 is the backend rejecting the request itself. Retrying spends the
  // caller's rate-limit allowance to get the same answer.
  it('does not retry a non-transient rejection', async () => {
    const fetchImpl = vi.fn(async () =>
      errorResponse(400, 'invalid_timeframe', 'unsupported timeframe'),
    ) as unknown as typeof fetch;

    await newClient(fetchImpl)
      .fetchKlines('BTCUSDT', '1h')
      .catch(() => {});

    expect(fetchImpl).toHaveBeenCalledTimes(1);
  });

  it('retries a server error and succeeds on a later attempt', async () => {
    let calls = 0;
    const fetchImpl = vi.fn(async () => {
      calls += 1;
      if (calls === 1) return errorResponse(503, 'service_unavailable', 'upstream unavailable');
      return jsonResponse({ symbol: 'BTCUSDT', timeframe: '1h', candles: [candle(0)], cached: false });
    }) as unknown as typeof fetch;

    const candles = await newClient(fetchImpl).fetchKlines('BTCUSDT', '1h');

    expect(calls).toBe(2);
    expect(candles).toHaveLength(1);
  });

  it('records the upstream status so the UI can show a degraded notice', async () => {
    const fetchImpl = vi.fn(async () =>
      jsonResponse({
        budget: {
          usedWeight: 120,
          ceiling: 900,
          backoffUntil: 0,
          inFlight: 1,
          degraded: false,
        },
        rateLimited: false,
        cacheDegraded: true,
        degraded: ['kline_cache'],
        serverAt: '2026-08-03T00:00:00Z',
      }),
    ) as unknown as typeof fetch;

    const client = newClient(fetchImpl);
    await client.fetchStatus();

    expect(client.queue.state().upstream?.degraded).toEqual(['kline_cache']);
  });
});

describe('RequestGate', () => {
  beforeEach(() => vi.useFakeTimers());
  afterEach(() => vi.useRealTimers());

  it('bounds how many requests run at once', async () => {
    const gate = new RequestGate(2);
    let running = 0;
    let peak = 0;

    const task = () =>
      gate.schedule(async () => {
        running += 1;
        peak = Math.max(peak, running);
        await new Promise((r) => setTimeout(r, 10));
        running -= 1;
      });

    const all = Promise.all([task(), task(), task(), task()]);
    await vi.advanceTimersByTimeAsync(100);
    await all;

    expect(peak).toBe(2);
  });

  // The backend answers 429 with Retry-After. Ignoring it and retrying immediately is how
  // a client turns its own limit into a hot loop.
  it('holds every request for the duration of a backoff', async () => {
    const gate = new RequestGate(4);
    gate.backoff(5_000);

    let ran = false;
    void gate.schedule(async () => {
      ran = true;
    });

    await vi.advanceTimersByTimeAsync(1_000);
    expect(ran).toBe(false);

    await vi.advanceTimersByTimeAsync(5_000);
    expect(ran).toBe(true);
  });

  // Concurrency alone lets fast responses run hundreds a second, which trips the API's
  // per-address limit within a second of a cold sweep. The bucket keeps the pace under it.
  it('paces requests to the sustained rate once the burst is spent', async () => {
    const gate = new RequestGate(100, undefined, 10, 5);
    let ran = 0;

    for (let i = 0; i < 15; i++) {
      void gate.schedule(async () => {
        ran += 1;
      });
    }

    await vi.advanceTimersByTimeAsync(0);
    expect(ran).toBe(5);

    await vi.advanceTimersByTimeAsync(500);
    expect(ran).toBe(10);

    await vi.advanceTimersByTimeAsync(500);
    expect(ran).toBe(15);
  });

  // A batch read costs the API one unit per ten symbols. Pacing by request count alone would
  // let a warm-cache sweep spend five units per request and trip the limit again.
  it('charges a request its cost against the bucket', async () => {
    const gate = new RequestGate(100, undefined, 10, 10);
    let ran = 0;

    for (let i = 0; i < 3; i++) {
      void gate.schedule(async () => {
        ran += 1;
      }, 5);
    }

    await vi.advanceTimersByTimeAsync(0);
    expect(ran).toBe(2);

    await vi.advanceTimersByTimeAsync(499);
    expect(ran).toBe(2);

    await vi.advanceTimersByTimeAsync(1);
    expect(ran).toBe(3);
  });

  it('reports pause state so the scan engine can stop outbound work', () => {
    const gate = new RequestGate();
    expect(gate.isPaused()).toBe(false);

    gate.pause();
    expect(gate.isPaused()).toBe(true);
    expect(gate.state().paused).toBe(true);

    gate.resume();
    expect(gate.isPaused()).toBe(false);
  });

  it('does not start queued work while paused', async () => {
    const gate = new RequestGate(1);
    gate.pause();

    let ran = false;
    void gate.schedule(async () => {
      ran = true;
    });

    await vi.advanceTimersByTimeAsync(1_000);
    expect(ran).toBe(false);

    gate.resume();
    await vi.advanceTimersByTimeAsync(0);
    expect(ran).toBe(true);
  });
});

describe('MarketDataClient batch klines', () => {
  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  function batchBody(symbols: string[], errors: string[] = []) {
    return {
      timeframe: '1h',
      series: symbols.map((symbol) => ({ symbol, candles: [candle(0)], cached: true })),
      errors: errors.map((symbol) => ({
        symbol,
        code: 'not_found',
        message: 'unknown or ineligible symbol',
      })),
    };
  }

  // A comma is a legal symbol character to the API, so the list must be repeated params,
  // and a listed non-ASCII pair has to survive the trip percent-encoded.
  it('sends one repeated symbol param per symbol, percent-encoding non-ASCII pairs', async () => {
    const fetchImpl = vi.fn(async (input: RequestInfo | URL) => {
      expect(String(input)).toBe(
        `${BASE}/v1/klines/batch?timeframe=1h&symbol=BTCUSDT` +
          `&symbol=${encodeURIComponent('币安人生USDT')}`,
      );
      return jsonResponse(batchBody(['BTCUSDT', '币安人生USDT']));
    }) as unknown as typeof fetch;

    const response = await newClient(fetchImpl).fetchKlinesBatch('1h', [
      'BTCUSDT',
      '币安人生USDT',
    ]);

    expect(fetchImpl).toHaveBeenCalledTimes(1);
    expect(response!.series.map((s) => s.symbol)).toEqual(['BTCUSDT', '币安人生USDT']);
  });

  it('surfaces per-item errors alongside the series that were served', async () => {
    const fetchImpl = vi.fn(async () =>
      jsonResponse(batchBody(['BTCUSDT'], ['ZZZUSDT'])),
    ) as unknown as typeof fetch;

    const response = await newClient(fetchImpl).fetchKlinesBatch('1h', ['BTCUSDT', 'ZZZUSDT']);

    expect(response!.series).toHaveLength(1);
    expect(response!.errors).toEqual([
      { symbol: 'ZZZUSDT', code: 'not_found', message: 'unknown or ineligible symbol' },
    ]);
  });

  it('issues no request for an empty batch', async () => {
    const fetchImpl = vi.fn() as unknown as typeof fetch;

    const response = await newClient(fetchImpl).fetchKlinesBatch('1h', []);

    expect(response).toEqual({ timeframe: '1h', series: [], errors: [] });
    expect(fetchImpl).not.toHaveBeenCalled();
  });

  // An API deployed before this web build has no batch route. Paying a 404 on every sweep
  // would be a request per sweep for nothing.
  it('stops asking for batches for the session after a 404', async () => {
    const fetchImpl = vi.fn(async () =>
      errorResponse(404, 'not_found', 'route not found'),
    ) as unknown as typeof fetch;
    const client = newClient(fetchImpl);

    expect(await client.fetchKlinesBatch('1h', ['BTCUSDT'])).toBeNull();
    expect(await client.fetchKlinesBatch('1h', ['ETHUSDT'])).toBeNull();
    expect(fetchImpl).toHaveBeenCalledTimes(1);
  });

  it('honours Retry-After on a 429 before retrying the batch', async () => {
    vi.useFakeTimers();
    let calls = 0;
    const fetchImpl = vi.fn(async () => {
      calls += 1;
      if (calls === 1) {
        return errorResponse(
          429,
          'rate_limited',
          'too many requests from this address',
          { retry_after_seconds: 2 },
          { 'retry-after': '2' },
        );
      }
      return jsonResponse(batchBody(['BTCUSDT']));
    }) as unknown as typeof fetch;
    const client = newClient(fetchImpl);

    const pending = client.fetchKlinesBatch('1h', ['BTCUSDT']);
    await vi.advanceTimersByTimeAsync(1_000);
    expect(calls).toBe(1);
    expect(client.queue.state().backoffUntil).not.toBeNull();

    await vi.advanceTimersByTimeAsync(2_000);
    const response = await pending;
    expect(calls).toBe(2);
    expect(response!.series).toHaveLength(1);
  });
});

// Market data is public on a developer's machine and behind a session in production, so the
// client offers a token whenever it can get one rather than branching on the deployment.
describe('MarketDataClient session token', () => {
  afterEach(() => vi.restoreAllMocks());

  function statusFetch() {
    return vi.fn(async () =>
      new Response(JSON.stringify({ budget: null, degraded: [] }), { status: 200 }),
    ) as unknown as typeof fetch;
  }

  function headerOf(fetchImpl: typeof fetch, name: string): string | null {
    const calls = (fetchImpl as unknown as ReturnType<typeof vi.fn>).mock.calls;
    const init = calls[0]?.[1] as { headers?: Record<string, string> } | undefined;
    return init?.headers?.[name] ?? null;
  }

  it('sends no authorization header when no token source is configured', async () => {
    const fetchImpl = statusFetch();
    await new MarketDataClient({ baseUrl: BASE, fetchImpl }).fetchStatus();
    expect(headerOf(fetchImpl, 'authorization')).toBeNull();
  });

  it('sends the bearer token when one is available', async () => {
    const fetchImpl = statusFetch();
    await new MarketDataClient({
      baseUrl: BASE,
      fetchImpl,
      getToken: async () => 'session-token',
    }).fetchStatus();
    expect(headerOf(fetchImpl, 'authorization')).toBe('Bearer session-token');
  });

  it('omits the header rather than sending an empty one when signed out', async () => {
    const fetchImpl = statusFetch();
    await new MarketDataClient({
      baseUrl: BASE,
      fetchImpl,
      getToken: async () => null,
    }).fetchStatus();
    expect(headerOf(fetchImpl, 'authorization')).toBeNull();
  });

  // Clerk rotates the session token, and a stale one is rejected exactly like a forged one.
  it('asks for a token per request rather than caching one', async () => {
    const fetchImpl = statusFetch();
    const getToken = vi.fn(async () => 'session-token');
    const client = new MarketDataClient({ baseUrl: BASE, fetchImpl, getToken });

    await client.fetchStatus();
    await client.fetchStatus();

    expect(getToken).toHaveBeenCalledTimes(2);
  });
});
