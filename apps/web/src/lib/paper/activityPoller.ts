import type { PaperActivityEntry } from '@trade-for-life/contracts';

/**
 * A page of a feed the poller can follow: entries ascending by `seq`, and the cursor to pass
 * back. Spot (`PaperActivityResponse`) and futures (`PaperFuturesActivityResponse`) share the
 * per-account seq and this shape.
 */
export interface ActivityPage<E extends { seq: number }> {
  entries: E[];
  nextCursor: number;
}

/** Poll cadence while the tab is visible. */
export const ACTIVITY_VISIBLE_MS = 3_000;
/** Poll cadence while the tab is hidden. Not zero: a fill should still be there on return. */
export const ACTIVITY_HIDDEN_MS = 15_000;
/** Page size sent as `limit`. */
export const ACTIVITY_PAGE_LIMIT = 100;
/** Pages drained in one tick, so a long backlog cannot pin the loop. */
const MAX_PAGES_PER_TICK = 20;

/** Where the poller keeps its `after` cursor between ticks (and between remounts). */
export interface CursorStore {
  get(): number;
  set(seq: number): void;
}

export interface ActivityPollerOptions<E extends { seq: number } = PaperActivityEntry> {
  fetchActivity: (after: number) => Promise<ActivityPage<E>>;
  /** Called with a non-empty batch of new entries, oldest first. */
  onEntries: (entries: E[]) => void;
  isVisible: () => boolean;
  /** Registers `listener` for visibility changes; returns the unsubscribe function. */
  subscribeVisibility: (listener: () => void) => () => void;
  cursorStore?: CursorStore;
  onError?: (error: unknown) => void;
  visibleMs?: number;
  hiddenMs?: number;
  /** Page size; a full page means more may be waiting and is drained straight away. */
  pageLimit?: number;
}

export interface ActivityPoller {
  start(): void;
  stop(): void;
  /** The seq of the newest entry seen so far (0 before any). */
  cursor(): number;
}

/** A cursor held only in memory for the lifetime of the tab. */
export function memoryCursorStore(initial = 0): CursorStore {
  let value = initial;
  return {
    get: () => value,
    set: (seq) => {
      value = seq;
    },
  };
}

// The "session" is the page's JS lifetime: remounting /paper keeps its place, a reload starts
// over. Keyed by account because a cursor is a per-account sequence number; reusing one
// account's cursor for another could silently skip that account's entries.
const sessionCursors = new Map<string, number>();

/** A cursor kept in module memory under `key` for the rest of the session. */
export function sessionCursorStore(key: string): CursorStore {
  return {
    get: () => sessionCursors.get(key) ?? 0,
    set: (seq) => {
      sessionCursors.set(key, seq);
    },
  };
}

/** Test seam: forgets every session cursor. */
export function clearSessionCursors(): void {
  sessionCursors.clear();
}

/**
 * Polls the activity feed with an `after` cursor.
 *
 * Framework-free so the cadence and cursor rules can be tested without a DOM. Ticks are
 * chained with `setTimeout` rather than `setInterval`, so a slow response can never overlap
 * the next request. Becoming visible polls immediately instead of waiting out the slow
 * hidden interval.
 */
export function createActivityPoller<E extends { seq: number } = PaperActivityEntry>(
  options: ActivityPollerOptions<E>,
): ActivityPoller {
  const visibleMs = options.visibleMs ?? ACTIVITY_VISIBLE_MS;
  const hiddenMs = options.hiddenMs ?? ACTIVITY_HIDDEN_MS;
  const pageLimit = options.pageLimit ?? ACTIVITY_PAGE_LIMIT;
  const store = options.cursorStore ?? memoryCursorStore();

  let running = false;
  let inFlight = false;
  let timer: ReturnType<typeof setTimeout> | null = null;
  let unsubscribe: (() => void) | null = null;
  // Bumped on every start/stop so a response that lands after stop() is dropped.
  let generation = 0;

  const clearTimer = () => {
    if (timer !== null) {
      clearTimeout(timer);
      timer = null;
    }
  };

  const schedule = () => {
    clearTimer();
    if (!running) return;
    timer = setTimeout(() => void tick(), options.isVisible() ? visibleMs : hiddenMs);
  };

  async function tick(): Promise<void> {
    timer = null;
    if (!running || inFlight) return;
    inFlight = true;
    const mine = generation;
    try {
      for (let page = 0; page < MAX_PAGES_PER_TICK; page += 1) {
        const response = await options.fetchActivity(store.get());
        if (mine !== generation) return;
        const { entries } = response;
        if (entries.length > 0) {
          // Trust the last entry rather than nextCursor alone: the cursor must never move
          // past an entry the caller has not been handed.
          const last = entries[entries.length - 1]!.seq;
          store.set(Math.max(store.get(), last, response.nextCursor));
          options.onEntries(entries);
        }
        if (entries.length < pageLimit) break;
      }
    } catch (error) {
      if (mine === generation) options.onError?.(error);
    } finally {
      if (mine === generation) {
        inFlight = false;
        schedule();
      }
    }
  }

  const onVisibilityChange = () => {
    // An in-flight tick reschedules from the current visibility when it settles.
    if (!running || inFlight) return;
    clearTimer();
    if (options.isVisible()) void tick();
    else schedule();
  };

  return {
    start() {
      if (running) return;
      running = true;
      generation += 1;
      unsubscribe = options.subscribeVisibility(onVisibilityChange);
      void tick();
    },
    stop() {
      running = false;
      generation += 1;
      inFlight = false;
      clearTimer();
      unsubscribe?.();
      unsubscribe = null;
    },
    cursor: () => store.get(),
  };
}
