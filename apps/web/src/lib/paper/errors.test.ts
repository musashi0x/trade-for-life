import { describe, expect, it } from 'vitest';
import type { PaperErrorCode } from '@trade-for-life/contracts';
import { ApiError, NetworkError } from '@/lib/api/marketData';
import {
  PAPER_ERROR_MESSAGES,
  describePaperError,
  isPaperErrorCode,
  showsServerMessage,
} from './errors';

const ALL_CODES = Object.keys(PAPER_ERROR_MESSAGES) as PaperErrorCode[];

const SERVER_MESSAGE_CODES: PaperErrorCode[] = [
  'PAPER_MIN_NOTIONAL',
  'PAPER_INVALID_PRICE',
  'PAPER_INVALID_QUANTITY',
  'PAPER_WOULD_TRIGGER_IMMEDIATELY',
  'PAPER_WOULD_MATCH_IMMEDIATELY',
  'PAPER_INVALID_STOP_PRICE',
  'PAPER_INVALID_TRAILING_DELTA',
  'PAPER_INVALID_OCO_PRICES',
  'PAPER_DEPOSIT_LIMIT',
  'PAPER_FUTURES_INSUFFICIENT_MARGIN',
  'PAPER_FUTURES_LEVERAGE_NOT_ALLOWED',
  'PAPER_FUTURES_MARGIN_REDUCE_LIMIT',
  'PAPER_TRANSFER_INSUFFICIENT',
  'PAPER_INVALID_BOT_CONFIG',
  'PAPER_BACKTEST_BUSY',
];

describe('describePaperError', () => {
  it('has a non-empty static message for every one of the twenty-four codes', () => {
    expect(ALL_CODES).toHaveLength(24);
    for (const code of ALL_CODES) {
      expect(PAPER_ERROR_MESSAGES[code].length).toBeGreaterThan(20);
    }
  });

  it('shows the server message, which carries the numbers, for validation codes', () => {
    expect(
      describePaperError(
        new ApiError('order value 1 USDT is below the minimum 5 USDT', 400, 'PAPER_MIN_NOTIONAL'),
      ),
    ).toBe('Order value 1 USDT is below the minimum 5 USDT.');
    expect(
      describePaperError(
        new ApiError(
          'price 100.005 is not a multiple of tick size 0.01',
          400,
          'PAPER_INVALID_PRICE',
        ),
      ),
    ).toBe('Price 100.005 is not a multiple of tick size 0.01.');
    expect(
      describePaperError(
        new ApiError('quantity 100.001 is above the maximum 100.', 400, 'PAPER_INVALID_QUANTITY'),
      ),
    ).toBe('Quantity 100.001 is above the maximum 100.');

    for (const code of SERVER_MESSAGE_CODES) {
      expect(showsServerMessage(code)).toBe(true);
      expect(describePaperError(new ApiError('server text', 400, code))).toBe('Server text.');
    }
  });

  it('falls back to the static message when a validation code arrives without text', () => {
    for (const code of SERVER_MESSAGE_CODES) {
      expect(describePaperError(new ApiError('', 400, code))).toBe(PAPER_ERROR_MESSAGES[code]);
      expect(describePaperError(new ApiError('   ', 400, code))).toBe(PAPER_ERROR_MESSAGES[code]);
    }
  });

  it('keeps its own text for codes whose server message adds nothing', () => {
    const staticCodes = ALL_CODES.filter((code) => !SERVER_MESSAGE_CODES.includes(code));
    expect(staticCodes).toHaveLength(9);
    for (const code of staticCodes) {
      expect(showsServerMessage(code)).toBe(false);
      expect(describePaperError(new ApiError('server text', 400, code))).toBe(
        PAPER_ERROR_MESSAGES[code],
      );
    }
  });

  it('names a missing order on 404 and rate limiting on 429', () => {
    expect(describePaperError(new ApiError('x', 404, 'http_error'))).toMatch(/not found/i);
    expect(describePaperError(new ApiError('x', 429, 'rate_limited'))).toMatch(/too many/i);
  });

  it('falls back to the server message, then a generic line', () => {
    expect(describePaperError(new ApiError('Upstream exploded', 502, 'upstream'))).toBe(
      'Upstream exploded',
    );
    expect(describePaperError(new NetworkError('http://x', new Error('boom')))).toMatch(
      /could not reach the API/,
    );
    expect(describePaperError('???')).toBe('Something went wrong. Try again.');
  });

  it('isPaperErrorCode rejects inherited and unknown keys', () => {
    expect(isPaperErrorCode('PAPER_MIN_NOTIONAL')).toBe(true);
    expect(isPaperErrorCode('PAPER_DEPOSIT_LIMIT')).toBe(true);
    expect(isPaperErrorCode('toString')).toBe(false);
    expect(isPaperErrorCode('nope')).toBe(false);
  });
});
