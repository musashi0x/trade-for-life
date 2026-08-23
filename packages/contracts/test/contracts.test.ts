/**
 * Smoke tests for the contract types.
 *
 * These are not exhaustive — TypeScript's structural typing is the real test for the shape
 * of the types. What we want from this file is a one-line guarantee that the symbols we
 * export resolve to the values the Go side and the rest of the web app expect. If a name
 * goes missing or gets renamed, the import below fails to compile and the test file
 * surfaces the regression immediately.
 */
import { describe, it, expect } from 'vitest';
import type {
  CrossoverConfirmedEvent,
  OptOutEntry,
  TelegramAlertMessage,
  TelegramLinkResponse,
  TelegramLinkStatus,
  UpdateOptOutRequest,
  UpdateWatchlistDirectionRequest,
  WatchlistDirection,
  WatchlistResponse,
  WatchlistRow,
} from '../src/index.js';

describe('telegram contract types', () => {
  it('WatchlistDirection narrows to the three documented values', () => {
    const up: WatchlistDirection = 'UP_ONLY';
    const down: WatchlistDirection = 'DOWN_ONLY';
    const both: WatchlistDirection = 'BOTH';
    expect([up, down, both]).toEqual(['UP_ONLY', 'DOWN_ONLY', 'BOTH']);
  });

  it('CrossoverConfirmedEvent carries the cross+confirm payload', () => {
    const event: CrossoverConfirmedEvent = {
      eventId: 'sha256:symbol:4h:2026-08-20T09:00:00Z',
      symbol: 'BTCUSDT',
      timeframe: '4h',
      direction: 'UP',
      confirmClose: 67432.1,
      confirmCandleOpenTime: '2026-08-20T09:00:00Z',
      crossCandleOpenTime: '2026-08-20T05:00:00Z',
      ema7AtConfirm: 67280.0,
      ema25AtConfirm: 67200.0,
      detectedAt: '2026-08-20T09:00:01.234Z',
      catchUp: true,
    };
    expect(event.timeframe).toBe('4h');
    expect(event.confirmClose).toBe(67432.1);
    expect(event.catchUp).toBe(true);
  });

  it('TelegramLinkStatus shape matches the /v1/telegram/status response', () => {
    const status: TelegramLinkStatus = {
      linked: true,
      chatIdMasked: '...4521',
      linkedAt: '2026-08-20T10:00:00Z',
      revokedAt: null,
      optOutCount: 3,
      watchlistDirectedCount: 1,
    };
    expect(status.linked).toBe(true);
  });

  it('TelegramLinkResponse carries a deep link to t.me', () => {
    const link: TelegramLinkResponse = {
      linkToken: 'tok_abc',
      botUsername: 'TradeForLifeBot',
      deepLink: 'https://t.me/TradeForLifeBot?start=tok_abc',
      expiresInSec: 600,
    };
    expect(link.deepLink.startsWith('https://t.me/')).toBe(true);
  });

  it('OptOutEntry and UpdateOptOutRequest round-trip', () => {
    const entry: OptOutEntry = { symbol: 'BTCUSDT', createdAt: '2026-08-20T10:00:00Z' };
    const req: UpdateOptOutRequest = { symbols: [entry.symbol] };
    expect(req.symbols).toContain('BTCUSDT');
  });

  it('UpdateWatchlistDirectionRequest is a single-symbol payload', () => {
    const req: UpdateWatchlistDirectionRequest = {
      symbol: 'SOLUSDT',
      direction: 'UP_ONLY',
    };
    expect(req.direction).toBe('UP_ONLY');
  });

  it('WatchlistRow exposes the telegramDirection field', () => {
    const row: WatchlistRow = {
      symbol: 'ETHUSDT',
      enabledTimeframes: ['1h', '4h'],
      telegramDirection: 'BOTH',
      createdAt: '2026-08-20T10:00:00Z',
      updatedAt: '2026-08-20T10:00:00Z',
    };
    expect(row.telegramDirection).toBe('BOTH');
  });

  it('WatchlistResponse is a rows envelope', () => {
    const resp: WatchlistResponse = { rows: [], count: 0 };
    expect(resp.rows).toHaveLength(0);
    expect(resp.count).toBe(0);
  });

  it('TelegramAlertMessage carries the rendered text', () => {
    const msg: TelegramAlertMessage = {
      kind: 'GENERAL_CROSSOVER',
      symbol: 'BTCUSDT',
      price: 67432.1,
      priceChangePercent24h: 2.34,
      direction: 'UP',
      timeframe: '4h',
      confirmClose: 67432.1,
      text: 'Cặp: BTCUSDT\nGiá (nến xác nhận): 67,432.10\n24h: +2.34%\nXu hướng: TĂNG\nĐã có nến xác nhận ở khung 4H',
    };
    expect(msg.text).toContain('Đã có nến xác nhận ở khung 4H');
  });
});
