import { describe, it, expect, vi } from 'vitest';
import { SignalsClient, SignalsDisabledError, signalsQueryString } from './signalsClient';
import { ApiError, NetworkError } from './marketData';

function jsonResponse(status: number, body: unknown) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'content-type': 'application/json' },
  });
}

describe('signalsQueryString', () => {
  it('is empty when no filter is set', () => {
    expect(signalsQueryString({})).toBe('');
    expect(signalsQueryString({ symbols: [] })).toBe('');
  });

  it('encodes every filter', () => {
    const qs = signalsQueryString({
      timeframe: '4h',
      direction: 'DOWN',
      symbols: ['BTCUSDT', 'ETHUSDT'],
      before: '120',
      limit: 25,
    });
    const params = new URLSearchParams(qs.slice(1));
    expect(params.get('timeframe')).toBe('4h');
    expect(params.get('direction')).toBe('DOWN');
    expect(params.get('symbol')).toBe('BTCUSDT,ETHUSDT');
    expect(params.get('before')).toBe('120');
    expect(params.get('limit')).toBe('25');
  });
});

describe('SignalsClient', () => {
  it('GET /v1/signals returns the page and sends the token when there is one', async () => {
    const fetchImpl = vi
      .fn()
      .mockResolvedValue(jsonResponse(200, { signals: [], nextBefore: null }));
    const client = new SignalsClient({
      baseUrl: 'http://api.test/',
      fetchImpl,
      getToken: async () => 'tok',
    });

    const page = await client.list({ timeframe: '1h' });

    expect(page).toEqual({ signals: [], nextBefore: null });
    expect(fetchImpl).toHaveBeenCalledWith(
      'http://api.test/v1/signals?timeframe=1h',
      expect.objectContaining({
        headers: expect.objectContaining({ authorization: 'Bearer tok' }),
      }),
    );
  });

  it('omits the authorization header when signed out', async () => {
    const fetchImpl = vi
      .fn()
      .mockResolvedValue(jsonResponse(200, { signals: [], nextBefore: null }));
    const client = new SignalsClient({ fetchImpl, getToken: async () => null });
    await client.list();
    expect(fetchImpl).toHaveBeenCalledWith(
      expect.any(String),
      expect.objectContaining({ headers: { accept: 'application/json' } }),
    );
  });

  it('maps 404 to SignalsDisabledError', async () => {
    const fetchImpl = vi
      .fn()
      .mockResolvedValue(jsonResponse(404, { error: { code: 'not_found', message: 'x' } }));
    const client = new SignalsClient({ fetchImpl });
    await expect(client.list()).rejects.toBeInstanceOf(SignalsDisabledError);
  });

  it('surfaces the error envelope as ApiError', async () => {
    const fetchImpl = vi.fn().mockResolvedValue(
      jsonResponse(400, {
        error: {
          code: 'bad_request',
          message: 'timeframe must be one of 1h, 4h, 1d',
          details: { field: 'timeframe' },
        },
      }),
    );
    const client = new SignalsClient({ fetchImpl });
    const err = await client.list().catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect((err as ApiError).status).toBe(400);
    expect((err as ApiError).code).toBe('bad_request');
    expect((err as ApiError).details).toEqual({ field: 'timeframe' });
  });

  it('wraps an unreachable API as NetworkError', async () => {
    const fetchImpl = vi.fn().mockRejectedValue(new TypeError('Failed to fetch'));
    const client = new SignalsClient({ fetchImpl });
    await expect(client.list()).rejects.toBeInstanceOf(NetworkError);
  });

  it('passes an abort through unchanged', async () => {
    const abort = new DOMException('aborted', 'AbortError');
    const fetchImpl = vi.fn().mockRejectedValue(abort);
    const client = new SignalsClient({ fetchImpl });
    await expect(client.list()).rejects.toBe(abort);
  });
});
