import { describe, it, expect, vi } from 'vitest';
import { TelegramClient } from './telegramClient';
import { ApiError } from './marketData';

function jsonResponse(status: number, body: unknown, headers: Record<string, string> = {}) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'content-type': 'application/json', ...headers },
  });
}

function emptyResponse(status: number) {
  return new Response(null, { status });
}

describe('TelegramClient', () => {
  it('POST /v1/telegram/link returns the deep link response', async () => {
    const fetchImpl = vi.fn().mockResolvedValue(
      jsonResponse(200, {
        linkToken: 'tok',
        botUsername: 'TradeForLifeBot',
        deepLink: 'https://t.me/TradeForLifeBot?start=tok',
        expiresInSec: 600,
      }),
    );
    const client = new TelegramClient({ getToken: async () => 't', fetchImpl });
    const out = await client.createLink();
    expect(out.deepLink).toContain('t.me/TradeForLifeBot');
    expect(out.linkToken).toBe('tok');
    expect(fetchImpl).toHaveBeenCalledOnce();
  });

  it('DELETE /v1/telegram/link returns void on 204', async () => {
    const fetchImpl = vi.fn().mockResolvedValue(emptyResponse(204));
    const client = new TelegramClient({ getToken: async () => 't', fetchImpl });
    await expect(client.revokeLink()).resolves.toBeUndefined();
  });

  it('PUT /v1/telegram/opt-out encodes the body and returns the status', async () => {
    const fetchImpl = vi.fn().mockResolvedValue(
      jsonResponse(200, { linked: false, optOut: ['BTCUSDT'], optOutCount: 1 }),
    );
    const client = new TelegramClient({ getToken: async () => 't', fetchImpl });
    const out = await client.setOptOut(['BTCUSDT']);
    expect(out.optOutCount).toBe(1);
    const call = fetchImpl.mock.calls[0] as [string, RequestInit];
    expect(call[0]).toContain('/v1/telegram/opt-out');
    expect(JSON.parse(call[1].body as string)).toEqual({ symbols: ['BTCUSDT'] });
  });

  it('PUT /v1/watchlist/:symbol/telegram-direction encodes the body', async () => {
    const fetchImpl = vi.fn().mockResolvedValue(
      jsonResponse(200, { symbol: 'BTCUSDT', direction: 'UP_ONLY' }),
    );
    const client = new TelegramClient({ getToken: async () => 't', fetchImpl });
    const out = await client.setWatchlistDirection('BTCUSDT', 'UP_ONLY');
    expect(out.direction).toBe('UP_ONLY');
    const call = fetchImpl.mock.calls[0] as [string, RequestInit];
    expect(call[0]).toContain('/v1/watchlist/BTCUSDT/telegram-direction');
  });

  it('decodes the standard error envelope', async () => {
    const fetchImpl = vi.fn().mockResolvedValue(
      jsonResponse(400, { error: { code: 'invalid_direction', message: 'bad' } }),
    );
    const client = new TelegramClient({ getToken: async () => 't', fetchImpl });
    await expect(client.setWatchlistDirection('BTC', 'BOTH' as never)).rejects.toBeInstanceOf(ApiError);
  });

  it('throws when not signed in', async () => {
    const fetchImpl = vi.fn();
    const client = new TelegramClient({ getToken: async () => null, fetchImpl });
    await expect(client.getStatus()).rejects.toThrow('not signed in');
    expect(fetchImpl).not.toHaveBeenCalled();
  });

  it('bearer token is included in the authorization header', async () => {
    const fetchImpl = vi.fn().mockResolvedValue(
      jsonResponse(200, { linked: false, optOut: [], optOutCount: 0 }),
    );
    const client = new TelegramClient({ getToken: async () => 'tok-abc', fetchImpl });
    await client.getStatus();
    const call = fetchImpl.mock.calls[0] as [string, RequestInit];
    expect((call[1].headers as Headers).get('authorization')).toBe('Bearer tok-abc');
  });
});
