import { describe, expect, it } from 'vitest';
import { probeFuturesAvailable } from './availability';

const answering = (status: number) => (async () => new Response('{}', { status })) as unknown as typeof fetch;

describe('probeFuturesAvailable', () => {
  it('reads a 404 as switched off and anything else as on', async () => {
    expect(await probeFuturesAvailable(answering(404), 'http://api.test')).toBe(false);
    expect(await probeFuturesAvailable(answering(200), 'http://api.test')).toBe(true);
    expect(await probeFuturesAvailable(answering(409), 'http://api.test')).toBe(true);
  });

  it('hides the entry point when the API cannot be reached', async () => {
    const failing = (async () => {
      throw new TypeError('network down');
    }) as unknown as typeof fetch;
    expect(await probeFuturesAvailable(failing, 'http://api.test')).toBe(false);
  });
});
