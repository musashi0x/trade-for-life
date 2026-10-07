import { describe, expect, it } from 'vitest';
import { ApiError } from '@/lib/api/marketData';
import { probeFuturesAvailable } from './availability';

const failing = (err: unknown) => async () => {
  throw err;
};

describe('probeFuturesAvailable', () => {
  it('reads a 404 as switched off and any other API answer as on', async () => {
    expect(await probeFuturesAvailable(async () => ({}))).toBe(true);
    expect(await probeFuturesAvailable(failing(new ApiError('x', 404, 'not_found')))).toBe(false);
    expect(await probeFuturesAvailable(failing(new ApiError('stale', 409, 'PAPER_PRICE_UNAVAILABLE')))).toBe(true);
  });

  it('hides the entry point when it cannot tell', async () => {
    expect(await probeFuturesAvailable(failing(new ApiError('x', 401, 'unauthorized')))).toBe(false);
    expect(await probeFuturesAvailable(failing(new TypeError('network down')))).toBe(false);
  });
});
