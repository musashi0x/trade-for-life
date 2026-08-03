import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { HttpError, RateLimitError, WeightedRequestQueue, shouldRetry } from './rateLimiter';

describe('WeightedRequestQueue', () => {
  beforeEach(() => {
    vi.useFakeTimers();
  });

  afterEach(() => {
    vi.useRealTimers();
  });

  it('runs a task and accounts for its weight', async () => {
    const queue = new WeightedRequestQueue(100, 4);

    await expect(queue.schedule(10, async () => 'ok')).resolves.toBe('ok');
    expect(queue.state().usedWeight).toBe(10);
    expect(queue.state().inFlight).toBe(0);
  });

  it('defers a request that would exceed the ceiling until weight ages out', async () => {
    const queue = new WeightedRequestQueue(100, 4);

    await queue.schedule(60, async () => null);
    await queue.schedule(30, async () => null);
    expect(queue.state().usedWeight).toBe(90);

    let ran = false;
    const pending = queue.schedule(60, async () => {
      ran = true;
      return 'third';
    });

    // Only 10 weight is free, so the third request must wait.
    await vi.advanceTimersByTimeAsync(1_000);
    expect(ran).toBe(false);
    expect(queue.state().queued).toBe(1);

    // Once the 60-weight entry leaves the rolling minute there is room again.
    await vi.advanceTimersByTimeAsync(60_000);
    await expect(pending).resolves.toBe('third');
    expect(ran).toBe(true);
  });

  it('drops weight out of the rolling window as time passes', async () => {
    const queue = new WeightedRequestQueue(100, 4);

    await queue.schedule(80, async () => null);
    expect(queue.state().usedWeight).toBe(80);

    await vi.advanceTimersByTimeAsync(61_000);
    expect(queue.state().usedWeight).toBe(0);
  });

  it('holds requests during a backoff and releases them once it expires', async () => {
    const queue = new WeightedRequestQueue(1000, 4);

    queue.backoff(5_000);

    let ran = false;
    const pending = queue.schedule(1, async () => {
      ran = true;
      return 'after-backoff';
    });

    await vi.advanceTimersByTimeAsync(4_000);
    expect(ran).toBe(false);

    await vi.advanceTimersByTimeAsync(2_000);
    await expect(pending).resolves.toBe('after-backoff');
  });

  it('extends rather than shortens an active backoff', () => {
    const queue = new WeightedRequestQueue(1000, 4);
    const start = Date.now();

    queue.backoff(10_000);
    queue.backoff(2_000);

    expect(queue.state().backoffUntil).toBe(start + 10_000);
  });

  it('halts new work while paused and resumes on demand', async () => {
    const queue = new WeightedRequestQueue(1000, 4);

    queue.pause();
    let ran = false;
    const pending = queue.schedule(1, async () => {
      ran = true;
      return 'ran';
    });

    await vi.advanceTimersByTimeAsync(10_000);
    expect(ran).toBe(false);
    expect(queue.isPaused()).toBe(true);

    queue.resume();
    await expect(pending).resolves.toBe('ran');
  });

  it('bounds concurrency', async () => {
    const queue = new WeightedRequestQueue(10_000, 2);

    let concurrent = 0;
    let peak = 0;
    const releases: (() => void)[] = [];

    const tasks = Array.from({ length: 5 }, () =>
      queue.schedule(1, async () => {
        concurrent += 1;
        peak = Math.max(peak, concurrent);
        await new Promise<void>((resolve) => releases.push(resolve));
        concurrent -= 1;
        return null;
      }),
    );

    // Let the first batch start, then drain one task at a time.
    for (let i = 0; i < 6; i++) {
      await vi.advanceTimersByTimeAsync(0);
      releases.shift()?.();
    }
    await vi.advanceTimersByTimeAsync(0);
    while (releases.length > 0) releases.shift()!();

    await Promise.all(tasks);
    expect(peak).toBeLessThanOrEqual(2);
    expect(peak).toBeGreaterThan(0);
  });

  it('serves waiters in FIFO order', async () => {
    const queue = new WeightedRequestQueue(100, 1);
    const order: number[] = [];

    const tasks = [1, 2, 3].map((n) =>
      queue.schedule(10, async () => {
        order.push(n);
        return n;
      }),
    );

    await vi.advanceTimersByTimeAsync(0);
    await Promise.all(tasks);

    expect(order).toEqual([1, 2, 3]);
  });

  it('releases the queue after an in-flight task throws', async () => {
    const queue = new WeightedRequestQueue(100, 1);

    await expect(
      queue.schedule(10, async () => {
        throw new Error('boom');
      }),
    ).rejects.toThrow('boom');

    expect(queue.state().inFlight).toBe(0);
    await expect(queue.schedule(10, async () => 'next')).resolves.toBe('next');
  });

  it('notifies subscribers of state changes', async () => {
    const queue = new WeightedRequestQueue(100, 4);
    const seen: number[] = [];

    const unsubscribe = queue.subscribe((state) => seen.push(state.usedWeight));
    await queue.schedule(25, async () => null);
    unsubscribe();

    expect(seen[0]).toBe(0);
    expect(seen[seen.length - 1]).toBe(25);
  });
});

describe('shouldRetry', () => {
  it('retries rate-limit errors', () => {
    expect(shouldRetry(new RateLimitError('limited', 1000, 429), 0)).toBe(true);
  });

  it('retries 5xx but not 4xx', () => {
    expect(shouldRetry(new HttpError('boom', 503), 0)).toBe(true);
    expect(shouldRetry(new HttpError('bad', 400), 0)).toBe(false);
  });

  it('retries plain network failures', () => {
    expect(shouldRetry(new TypeError('fetch failed'), 0)).toBe(true);
  });

  it('stops after the final attempt', () => {
    expect(shouldRetry(new HttpError('boom', 503), 2)).toBe(false);
  });
});
