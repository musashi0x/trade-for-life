import { describe, expect, it } from 'vitest';
import { ApiError, NetworkError } from '@/lib/api/marketData';
import { PAPER_ERROR_MESSAGES, describePaperError, isPaperErrorCode } from './errors';

describe('describePaperError', () => {
  it('maps every PAPER_* code to its own non-empty message', () => {
    const codes = Object.keys(PAPER_ERROR_MESSAGES);
    expect(codes).toHaveLength(9);
    for (const code of codes) {
      const text = describePaperError(new ApiError('server text', 400, code));
      expect(text).toBe(PAPER_ERROR_MESSAGES[code as keyof typeof PAPER_ERROR_MESSAGES]);
      expect(text).not.toBe('server text');
      expect(text.length).toBeGreaterThan(20);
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
    expect(isPaperErrorCode('toString')).toBe(false);
    expect(isPaperErrorCode('nope')).toBe(false);
  });
});
