import { describe, expect, it, vi } from 'vitest';
import { ApiError } from './marketData';
import { PaperFuturesClient } from './paperFuturesClient';

function client(fetchImpl: typeof fetch) {
  return new PaperFuturesClient({
    getToken: async () => 'tok',
    baseUrl: 'http://api.test',
    fetchImpl,
    sleep: async () => undefined,
    idGenerator: () => 'gen-1',
  });
}

describe('PaperFuturesClient', () => {
  it('replaces the bot config with PUT and pages decisions with before', async () => {
    const calls: { url: string; init: RequestInit }[] = [];
    const fetchImpl = vi.fn(async (url: string | URL | Request, init?: RequestInit) => {
      calls.push({ url: String(url), init: init ?? {} });
      return new Response(JSON.stringify({ decisions: [], nextBefore: null }), { status: 200 });
    }) as unknown as typeof fetch;
    const c = client(fetchImpl);
    const config = {
      enabled: true, timeframe: '4h' as const, marginUsdt: '100', leverage: 3, maxPositions: 5,
      stopLossPct: '2', takeProfitPct: '4', direction: 'BOTH' as const, symbolScope: 'WATCHLIST' as const,
      onOpposite: 'REVERSE' as const, entryBollinger: true, minVolumeRatio: '1.2', trailingStop: 'EMA7' as const,
    };
    await c.putBotConfig(config);
    await c.listBotDecisions({ before: 'cur', limit: 20 });
    expect(calls[0]!.url).toBe('http://api.test/v1/paper/bot');
    expect(calls[0]!.init.method).toBe('PUT');
    expect(JSON.parse(String(calls[0]!.init.body))).toEqual(config);
    expect(calls[1]!.url).toBe('http://api.test/v1/paper/bot/decisions?before=cur&limit=20');
  });

  it('surfaces 404 from the bot config when the bot is off', async () => {
    const fetchImpl = vi.fn(async () =>
      new Response(JSON.stringify({ error: { code: 'not_found', message: 'Not Found' } }), { status: 404 }),
    ) as unknown as typeof fetch;
    await expect(client(fetchImpl).getBotConfig()).rejects.toMatchObject({ status: 404 });
  });

  it('sends the bearer token and a generated clientOrderId once', async () => {
    const calls: { url: string; init: RequestInit }[] = [];
    const fetchImpl = vi.fn(async (url: string | URL | Request, init?: RequestInit) => {
      calls.push({ url: String(url), init: init ?? {} });
      return new Response(JSON.stringify({ order: {}, fills: [], position: null }), { status: 201 });
    }) as unknown as typeof fetch;
    await client(fetchImpl).placeOrder({ symbol: 'BTCUSDT', side: 'BUY', type: 'MARKET', quantity: '0.01' });
    expect(calls[0]!.url).toBe('http://api.test/v1/paper/futures/orders');
    expect(new Headers(calls[0]!.init.headers).get('authorization')).toBe('Bearer tok');
    expect(JSON.parse(String(calls[0]!.init.body)).clientOrderId).toBe('gen-1');
  });

  it('retries a 429 once with the same transfer clientRef', async () => {
    const bodies: string[] = [];
    let n = 0;
    const fetchImpl = vi.fn(async (_url: string | URL | Request, init?: RequestInit) => {
      bodies.push(String(init?.body));
      n += 1;
      return n === 1
        ? new Response('', { status: 429 })
        : new Response(JSON.stringify({ simulated: true }), { status: 201 });
    }) as unknown as typeof fetch;
    await client(fetchImpl).transfer({ type: 'SPOT_TO_FUTURES', amount: '100' });
    expect(bodies).toHaveLength(2);
    expect(bodies[0]).toBe(bodies[1]);
    expect(JSON.parse(bodies[0]!).clientRef).toBe('gen-1');
  });

  it('sends the token to the premium index when there is one, and decodes error envelopes', async () => {
    const fetchImpl = vi.fn(async (_url: string | URL | Request, init?: RequestInit) => {
      expect(new Headers(init?.headers).get('authorization')).toBe('Bearer tok');
      return new Response(
        JSON.stringify({ error: { code: 'PAPER_FUTURES_SYMBOL_UNAVAILABLE', message: 'no such symbol' } }),
        { status: 400 },
      );
    }) as unknown as typeof fetch;
    await expect(client(fetchImpl).getPremiumIndex('NOPEUSDT')).rejects.toMatchObject({
      status: 400,
      code: 'PAPER_FUTURES_SYMBOL_UNAVAILABLE',
    });
    await expect(client(fetchImpl).getPremiumIndex('NOPEUSDT')).rejects.toBeInstanceOf(ApiError);
  });

  it('reads the premium index signed out, where the deployment allows it', async () => {
    const fetchImpl = vi.fn(async (_url: string | URL | Request, init?: RequestInit) => {
      expect(new Headers(init?.headers).get('authorization')).toBeNull();
      return new Response(JSON.stringify({ symbol: 'BTCUSDT', markPrice: '1' }), { status: 200 });
    }) as unknown as typeof fetch;
    const anonymous = new PaperFuturesClient({ getToken: async () => null, baseUrl: 'http://api.test', fetchImpl });
    await expect(anonymous.getPremiumIndex('BTCUSDT')).resolves.toMatchObject({ markPrice: '1' });
    await expect(anonymous.getAccount()).rejects.toThrow('not signed in');
  });
});
