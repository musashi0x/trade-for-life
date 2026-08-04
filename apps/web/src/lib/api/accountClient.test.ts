import { describe, expect, it, vi } from 'vitest';
import { AccountClient, NotSignedInError } from './accountClient';
import { ApiError } from './marketData';
import { DEFAULT_SETTINGS } from '@/lib/constants';

const BASE = 'https://api.test';
const TOKEN = 'session-token-abc';

function jsonResponse(body: unknown, init: ResponseInit = {}): Response {
  return new Response(JSON.stringify(body), {
    status: 200,
    headers: { 'content-type': 'application/json' },
    ...init,
  });
}

function newClient(fetchImpl: typeof fetch, token: string | null = TOKEN) {
  return new AccountClient({
    baseUrl: BASE,
    fetchImpl,
    getToken: async () => token,
    sleep: async () => {},
  });
}

describe('AccountClient', () => {
  it('attaches the session token to every request', async () => {
    const seen: Array<Record<string, string>> = [];
    const fetchImpl = vi.fn(async (_input: RequestInfo | URL, init?: RequestInit) => {
      const headers = new Headers(init?.headers);
      seen.push(Object.fromEntries(headers.entries()));
      return jsonResponse({ symbols: [], count: 0, max: 50 });
    }) as unknown as typeof fetch;

    const client = newClient(fetchImpl);
    await client.watchlist();
    await client.addWatchlistSymbol('BTCUSDT');

    expect(seen).toHaveLength(2);
    for (const headers of seen) {
      expect(headers['authorization']).toBe(`Bearer ${TOKEN}`);
    }
  });

  // The API derives the owner from the verified token. Sending an account identifier would
  // at best be ignored and at worst invite a server that trusts it.
  it('sends no account identifier of its own', async () => {
    const calls: Array<{ url: string; body: string | null }> = [];
    const fetchImpl = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      calls.push({ url: String(input), body: (init?.body as string) ?? null });
      return jsonResponse({ symbols: ['BTCUSDT'], count: 1, max: 50 });
    }) as unknown as typeof fetch;

    const client = newClient(fetchImpl);
    await client.watchlist();
    await client.replaceWatchlist(['BTCUSDT']);
    await client.saveSettings(DEFAULT_SETTINGS);

    for (const call of calls) {
      expect(call.url).not.toMatch(/user|clerk|sub=/i);
      if (call.body) {
        expect(call.body).not.toMatch(/clerk_user_id|userId/i);
      }
    }
  });

  it('refuses to send a request with no session', async () => {
    const fetchImpl = vi.fn() as unknown as typeof fetch;
    const client = newClient(fetchImpl, null);

    await expect(client.watchlist()).rejects.toBeInstanceOf(NotSignedInError);
    expect(fetchImpl).not.toHaveBeenCalled();
  });

  // Clerk rotates the session token, so a cached one produces a 401 that looks to the user
  // like being signed out.
  it('fetches a fresh token per request rather than caching one', async () => {
    let issued = 0;
    const seen: string[] = [];
    const fetchImpl = vi.fn(async (_input: RequestInfo | URL, init?: RequestInit) => {
      seen.push(new Headers(init?.headers).get('authorization') ?? '');
      return jsonResponse({ symbols: [], count: 0, max: 50 });
    }) as unknown as typeof fetch;

    const client = new AccountClient({
      baseUrl: BASE,
      fetchImpl,
      getToken: async () => `token-${++issued}`,
      sleep: async () => {},
    });

    await client.watchlist();
    await client.watchlist();

    expect(seen).toEqual(['Bearer token-1', 'Bearer token-2']);
  });

  it('surfaces the error envelope as an ApiError', async () => {
    const fetchImpl = vi.fn(async () =>
      new Response(
        JSON.stringify({
          error: { code: 'conflict', message: 'the watchlist is full', details: { max: 50 } },
        }),
        { status: 409, headers: { 'content-type': 'application/json' } },
      ),
    ) as unknown as typeof fetch;

    const error = await newClient(fetchImpl)
      .addWatchlistSymbol('BTCUSDT')
      .catch((e: unknown) => e);

    expect(error).toBeInstanceOf(ApiError);
    expect((error as ApiError).status).toBe(409);
    expect((error as ApiError).code).toBe('conflict');
    expect((error as ApiError).details?.max).toBe(50);
  });

  it('retries once on a rate-limit rejection, honouring Retry-After', async () => {
    let calls = 0;
    const fetchImpl = vi.fn(async () => {
      calls += 1;
      if (calls === 1) {
        return new Response(
          JSON.stringify({ error: { code: 'rate_limited', message: 'too many requests' } }),
          { status: 429, headers: { 'content-type': 'application/json', 'retry-after': '1' } },
        );
      }
      return jsonResponse({ symbols: ['BTCUSDT'], count: 1, max: 50 });
    }) as unknown as typeof fetch;

    const result = await newClient(fetchImpl).addWatchlistSymbol('BTCUSDT');

    expect(calls).toBe(2);
    expect(result.symbols).toEqual(['BTCUSDT']);
  });

  // More than one retry would queue a user's edits behind a limit they are already over.
  it('gives up after one rate-limit retry', async () => {
    let calls = 0;
    const fetchImpl = vi.fn(async () => {
      calls += 1;
      return new Response(
        JSON.stringify({ error: { code: 'rate_limited', message: 'too many requests' } }),
        { status: 429, headers: { 'content-type': 'application/json' } },
      );
    }) as unknown as typeof fetch;

    await expect(newClient(fetchImpl).watchlist()).rejects.toBeInstanceOf(ApiError);
    expect(calls).toBe(2);
  });

  it('reads the settings response including whether the account has saved any', async () => {
    const fetchImpl = vi.fn(async () =>
      jsonResponse({ settings: DEFAULT_SETTINGS, saved: false }),
    ) as unknown as typeof fetch;

    const response = await newClient(fetchImpl).settings();

    expect(response.saved).toBe(false);
    expect(response.settings.anchorTimeframe).toBe(DEFAULT_SETTINGS.anchorTimeframe);
  });
});
