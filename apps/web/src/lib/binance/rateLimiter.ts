import {
  MAX_CONCURRENT_REQUESTS,
  WEIGHT_SAFETY_CEILING,
  REQUEST_MAX_RETRIES,
} from '@/lib/constants';

const WINDOW_MS = 60_000;

export interface RateLimitState {
  /** Weight consumed inside the current rolling minute. */
  usedWeight: number;
  ceiling: number;
  /** Epoch ms until which all outbound requests are paused, or null when not backing off. */
  backoffUntil: number | null;
  inFlight: number;
  queued: number;
  paused: boolean;
}

export type RateLimitListener = (state: RateLimitState) => void;

export class RateLimitError extends Error {
  constructor(
    message: string,
    readonly retryAfterMs: number,
    readonly status: number,
  ) {
    super(message);
    this.name = 'RateLimitError';
  }
}

export class HttpError extends Error {
  constructor(
    message: string,
    readonly status: number,
  ) {
    super(message);
    this.name = 'HttpError';
  }
}

interface WeightEntry {
  at: number;
  weight: number;
}

interface Waiter {
  weight: number;
  release: () => void;
}

/**
 * Serializes Binance REST calls behind a rolling one-minute weight budget.
 *
 * Binance bans an IP that blows its weight allowance, so the queue holds itself to a
 * ceiling under the documented limit and defers rather than dropping work. Concurrency
 * is bounded separately: weight is the hard constraint, but unbounded parallelism would
 * still burst past the ceiling between accounting updates.
 *
 * Waiters are woken by events (a request finishing, a backoff expiring, weight ageing
 * out of the window) rather than by polling — a poll loop would spin the microtask
 * queue and starve the very timers it is waiting on.
 */
export class WeightedRequestQueue {
  private history: WeightEntry[] = [];
  private inFlight = 0;
  private waiters: Waiter[] = [];
  private backoffUntil: number | null = null;
  private paused = false;
  private timer: ReturnType<typeof setTimeout> | null = null;
  private listeners = new Set<RateLimitListener>();

  constructor(
    private readonly ceiling: number = WEIGHT_SAFETY_CEILING,
    private readonly maxConcurrent: number = MAX_CONCURRENT_REQUESTS,
  ) {}

  subscribe(listener: RateLimitListener): () => void {
    this.listeners.add(listener);
    listener(this.state());
    return () => {
      this.listeners.delete(listener);
    };
  }

  state(): RateLimitState {
    return {
      usedWeight: this.usedWeight(),
      ceiling: this.ceiling,
      backoffUntil: this.backoffUntil,
      inFlight: this.inFlight,
      queued: this.waiters.length,
      paused: this.paused,
    };
  }

  pause(): void {
    this.paused = true;
    this.clearTimer();
    this.emit();
  }

  resume(): void {
    this.paused = false;
    this.pump();
    this.emit();
  }

  isPaused(): boolean {
    return this.paused;
  }

  /** Applies a global backoff, used when Binance answers 429/418. */
  backoff(ms: number): void {
    const until = Date.now() + ms;
    this.backoffUntil = Math.max(this.backoffUntil ?? 0, until);
    this.scheduleWake();
    this.emit();
  }

  private prune(): void {
    const cutoff = Date.now() - WINDOW_MS;
    if (this.history.length > 0 && this.history[0]!.at <= cutoff) {
      this.history = this.history.filter((e) => e.at > cutoff);
    }
  }

  private usedWeight(): number {
    this.prune();
    return this.history.reduce((sum, e) => sum + e.weight, 0);
  }

  private canStart(weight: number): boolean {
    if (this.paused) return false;
    if (this.inFlight >= this.maxConcurrent) return false;
    if (this.backoffUntil !== null && Date.now() < this.backoffUntil) return false;
    return this.usedWeight() + weight <= this.ceiling;
  }

  /**
   * Milliseconds until `weight` could fit, or null when the release is event-driven
   * (paused, or waiting on an in-flight request to finish) and no timer is useful.
   */
  private delayUntilRunnable(weight: number): number | null {
    if (this.paused) return null;

    const now = Date.now();
    if (this.backoffUntil !== null && now < this.backoffUntil) return this.backoffUntil - now;
    if (this.inFlight >= this.maxConcurrent) return null;

    this.prune();
    const used = this.history.reduce((sum, e) => sum + e.weight, 0);
    let needToFree = used + weight - this.ceiling;
    if (needToFree <= 0) return 0;

    // Walk the window oldest-first until enough weight has aged out.
    for (const entry of this.history) {
      needToFree -= entry.weight;
      if (needToFree <= 0) return Math.max(0, entry.at + WINDOW_MS - now);
    }

    // Even an empty window cannot fit this request; it would never run.
    return null;
  }

  private clearTimer(): void {
    if (this.timer !== null) {
      clearTimeout(this.timer);
      this.timer = null;
    }
  }

  private scheduleWake(): void {
    const head = this.waiters[0];
    if (!head) return;

    const delay = this.delayUntilRunnable(head.weight);
    if (delay === null) return;

    this.clearTimer();
    this.timer = setTimeout(() => {
      this.timer = null;
      this.pump();
    }, delay);
  }

  /** Starts as many queued waiters as the current budget allows, FIFO. */
  private pump(): void {
    while (this.waiters.length > 0 && this.canStart(this.waiters[0]!.weight)) {
      const waiter = this.waiters.shift()!;
      this.reserve(waiter.weight);
      waiter.release();
    }
    this.clearTimer();
    this.scheduleWake();
    this.emit();
  }

  private emit(): void {
    if (this.listeners.size === 0) return;
    const snapshot = this.state();
    for (const listener of this.listeners) listener(snapshot);
  }

  /**
   * Claims a concurrency slot and its weight. This must happen synchronously at the
   * moment the slot is granted: if it were deferred to after the caller's `await`,
   * a burst of callers scheduled in one tick would all see an empty queue and start
   * together, blowing straight past both limits.
   */
  private reserve(weight: number): void {
    this.history.push({ at: Date.now(), weight });
    this.inFlight += 1;
  }

  private acquire(weight: number): Promise<void> {
    // Queue behind existing waiters even when there is room, so the queue stays FIFO
    // and a steady trickle of small requests cannot starve a larger one.
    if (this.waiters.length === 0 && this.canStart(weight)) {
      this.reserve(weight);
      this.emit();
      return Promise.resolve();
    }

    return new Promise<void>((resolve) => {
      this.waiters.push({ weight, release: resolve });
      this.scheduleWake();
      this.emit();
    });
  }

  /**
   * Runs `task` once the rolling window has room for `weight`.
   * Retries are the caller's concern; rate-limit backoff is global and applied here.
   */
  async schedule<T>(weight: number, task: () => Promise<T>): Promise<T> {
    await this.acquire(weight);
    try {
      return await task();
    } finally {
      this.inFlight -= 1;
      this.pump();
    }
  }
}

/** Exponential backoff: 500ms, 1s, 2s. */
export function retryDelayMs(attempt: number): number {
  return 500 * 2 ** attempt;
}

export function shouldRetry(error: unknown, attempt: number): boolean {
  if (attempt >= REQUEST_MAX_RETRIES - 1) return false;
  if (error instanceof RateLimitError) return true;
  if (error instanceof HttpError) return error.status >= 500;
  return true; // network-level failure
}
