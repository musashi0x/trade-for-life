import { describe, it, expect, vi } from 'vitest';
import { TickersClient, TickersDisabledError, formatPair } from './tickersClient';
import { ApiError, NetworkError } from './marketData';

function jsonResponse(status: number, body: unknown) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'content-type': 'application/json' },
  });
}

const btc = {
  symbol: 'BTCUSDT',
  open: '85000',
  high: '86000',
  low: '83000',
  last: '83851.42',
  volume: '100',
  quoteVolume: '8385142',
  change: '-1148.58',
  changePercent: '-1.35',
  eventTime: 1700,
};

describe('TickersClient', () => {
  it('reads the list with the limit and the session token', async () => {
    const fetchImpl = vi.fn().mockResolvedValue(jsonResponse(200, { tickers: [btc] }));
    const client = new TickersClient({
      baseUrl: 'http://api.test/',
      fetchImpl,
      getToken: async () => 'tok',
    });

    const response = await client.list(20);

    expect(response.tickers).toEqual([btc]);
    const [url, init] = fetchImpl.mock.calls[0]!;
    expect(url).toBe('http://api.test/v1/market/tickers?limit=20');
    expect(init.headers.authorization).toBe('Bearer tok');
  });

  it('sends no limit or token when neither is given', async () => {
    const fetchImpl = vi.fn().mockResolvedValue(jsonResponse(200, { tickers: [] }));
    await new TickersClient({ baseUrl: 'http://api.test', fetchImpl }).list();

    const [url, init] = fetchImpl.mock.calls[0]!;
    expect(url).toBe('http://api.test/v1/market/tickers');
    expect(init.headers.authorization).toBeUndefined();
  });

  it('turns a 404 into TickersDisabledError', async () => {
    const fetchImpl = vi.fn().mockResolvedValue(new Response('', { status: 404 }));
    await expect(new TickersClient({ fetchImpl }).list()).rejects.toBeInstanceOf(
      TickersDisabledError,
    );
  });

  it('surfaces the error envelope as an ApiError', async () => {
    const fetchImpl = vi.fn().mockResolvedValue(
      jsonResponse(500, { error: { code: 'internal', message: 'boom' } }),
    );
    const error = await new TickersClient({ fetchImpl }).list().catch((e: unknown) => e);
    expect(error).toBeInstanceOf(ApiError);
    expect((error as ApiError).status).toBe(500);
    expect((error as ApiError).code).toBe('internal');
  });

  it('wraps a failed fetch as a NetworkError', async () => {
    const fetchImpl = vi.fn().mockRejectedValue(new TypeError('offline'));
    await expect(new TickersClient({ fetchImpl }).list()).rejects.toBeInstanceOf(NetworkError);
  });
});

describe('formatPair', () => {
  it('splits the USDT quote off', () => {
    expect(formatPair('BTCUSDT')).toBe('BTC/USDT');
    expect(formatPair('1000SATSUSDT')).toBe('1000SATS/USDT');
  });

  it('leaves anything else untouched', () => {
    expect(formatPair('USDT')).toBe('USDT');
    expect(formatPair('BTCFDUSD')).toBe('BTCFDUSD');
  });
});
