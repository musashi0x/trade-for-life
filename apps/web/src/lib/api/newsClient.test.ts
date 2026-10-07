import { describe, it, expect, vi } from 'vitest';
import { NewsClient, NewsDisabledError, newsQueryString } from './newsClient';
import { ApiError, NetworkError } from './marketData';

function jsonResponse(status: number, body: unknown) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'content-type': 'application/json' },
  });
}

describe('newsQueryString', () => {
  it('is empty when no filter is set', () => {
    expect(newsQueryString({})).toBe('');
    expect(newsQueryString({ sources: [], symbols: [] })).toBe('');
  });

  it('encodes every filter', () => {
    const qs = newsQueryString({
      sources: ['binance', 'coindesk'],
      category: 'listing',
      symbols: ['BTCUSDT', 'ETHUSDT'],
      before: 'abc123',
      limit: 25,
    });
    const params = new URLSearchParams(qs.slice(1));
    expect(params.get('source')).toBe('binance,coindesk');
    expect(params.get('category')).toBe('listing');
    expect(params.get('symbol')).toBe('BTCUSDT,ETHUSDT');
    expect(params.get('before')).toBe('abc123');
    expect(params.get('limit')).toBe('25');
  });

  it('percent-encodes an opaque cursor', () => {
    const qs = newsQueryString({ before: 'a b&c=d' });
    expect(new URLSearchParams(qs.slice(1)).get('before')).toBe('a b&c=d');
    expect(qs).not.toContain('&c=d');
  });
});

describe('NewsClient', () => {
  it('GET /v1/news returns the page and sends the token when there is one', async () => {
    const fetchImpl = vi.fn().mockResolvedValue(jsonResponse(200, { items: [], nextBefore: null }));
    const client = new NewsClient({
      baseUrl: 'http://api.test/',
      fetchImpl,
      getToken: async () => 'tok',
    });

    const page = await client.list({ category: 'news' });

    expect(page).toEqual({ items: [], nextBefore: null });
    expect(fetchImpl).toHaveBeenCalledWith(
      'http://api.test/v1/news?category=news',
      expect.objectContaining({
        headers: expect.objectContaining({ authorization: 'Bearer tok' }),
      }),
    );
  });

  it('omits the authorization header when signed out', async () => {
    const fetchImpl = vi.fn().mockResolvedValue(jsonResponse(200, { items: [], nextBefore: null }));
    const client = new NewsClient({ fetchImpl, getToken: async () => null });
    await client.list();
    expect(fetchImpl).toHaveBeenCalledWith(
      expect.any(String),
      expect.objectContaining({ headers: { accept: 'application/json' } }),
    );
  });

  it('maps 404 to NewsDisabledError', async () => {
    const fetchImpl = vi
      .fn()
      .mockResolvedValue(jsonResponse(404, { error: { code: 'not_found', message: 'x' } }));
    const client = new NewsClient({ fetchImpl });
    await expect(client.list()).rejects.toBeInstanceOf(NewsDisabledError);
  });

  it('surfaces the error envelope as ApiError', async () => {
    const fetchImpl = vi.fn().mockResolvedValue(
      jsonResponse(400, {
        error: {
          code: 'bad_request',
          message: 'category must be one of news, listing, delisting',
          details: { field: 'category' },
        },
      }),
    );
    const client = new NewsClient({ fetchImpl });
    const err = await client.list().catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect((err as ApiError).status).toBe(400);
    expect((err as ApiError).code).toBe('bad_request');
    expect((err as ApiError).details).toEqual({ field: 'category' });
  });

  it('falls back to a status-derived error when the body is not an envelope', async () => {
    const fetchImpl = vi.fn().mockResolvedValue(new Response('boom', { status: 502 }));
    const client = new NewsClient({ fetchImpl });
    const err = await client.list().catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect((err as ApiError).status).toBe(502);
    expect((err as ApiError).code).toBe('http_error');
  });

  it('wraps an unreachable API as NetworkError', async () => {
    const fetchImpl = vi.fn().mockRejectedValue(new TypeError('Failed to fetch'));
    const client = new NewsClient({ fetchImpl });
    await expect(client.list()).rejects.toBeInstanceOf(NetworkError);
  });

  it('passes an abort through unchanged', async () => {
    const abort = new DOMException('aborted', 'AbortError');
    const fetchImpl = vi.fn().mockRejectedValue(abort);
    const client = new NewsClient({ fetchImpl });
    await expect(client.list()).rejects.toBe(abort);
  });
});
