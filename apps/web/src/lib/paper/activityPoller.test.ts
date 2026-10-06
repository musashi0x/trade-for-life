import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { PaperActivityEntry, PaperActivityResponse } from '@trade-for-life/contracts';
import {
  clearSessionCursors,
  createActivityPoller,
  memoryCursorStore,
  sessionCursorStore,
} from './activityPoller';

function entry(seq: number): PaperActivityEntry {
  return {
    seq,
    type: 'ORDER_CREATED',
    order: null,
    fill: null,
    deposit: null,
    createdAt: '2026-10-06T08:00:00Z',
    orderListId: null,
  };
}

function page(...seqs: number[]): PaperActivityResponse {
  return { entries: seqs.map(entry), nextCursor: seqs.at(-1) ?? 0 };
}

function harness(overrides: { visible?: boolean } = {}) {
  let visible = overrides.visible ?? true;
  let listener: (() => void) | null = null;
  const unsubscribe = vi.fn(() => {
    listener = null;
  });
  return {
    isVisible: () => visible,
    subscribeVisibility: (l: () => void) => {
      listener = l;
      return unsubscribe;
    },
    setVisible(v: boolean) {
      visible = v;
      listener?.();
    },
    unsubscribe,
    hasListener: () => listener !== null,
  };
}

describe('createActivityPoller', () => {
  beforeEach(() => {
    vi.useFakeTimers();
  });
  afterEach(() => {
    vi.useRealTimers();
    clearSessionCursors();
  });

  it('polls immediately, then every 3s while visible', async () => {
    const h = harness();
    const fetchActivity = vi.fn().mockResolvedValue(page());
    const poller = createActivityPoller({ fetchActivity, onEntries: vi.fn(), ...h });
    poller.start();
    await vi.advanceTimersByTimeAsync(0);
    expect(fetchActivity).toHaveBeenCalledTimes(1);

    await vi.advanceTimersByTimeAsync(2_999);
    expect(fetchActivity).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(1);
    expect(fetchActivity).toHaveBeenCalledTimes(2);
    await vi.advanceTimersByTimeAsync(3_000);
    expect(fetchActivity).toHaveBeenCalledTimes(3);
    poller.stop();
  });

  it('polls every 15s while hidden', async () => {
    const h = harness({ visible: false });
    const fetchActivity = vi.fn().mockResolvedValue(page());
    const poller = createActivityPoller({ fetchActivity, onEntries: vi.fn(), ...h });
    poller.start();
    await vi.advanceTimersByTimeAsync(0);
    expect(fetchActivity).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(14_999);
    expect(fetchActivity).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(1);
    expect(fetchActivity).toHaveBeenCalledTimes(2);
    poller.stop();
  });

  it('slows to 15s when the tab hides and polls at once when it shows again', async () => {
    const h = harness();
    const fetchActivity = vi.fn().mockResolvedValue(page());
    const poller = createActivityPoller({ fetchActivity, onEntries: vi.fn(), ...h });
    poller.start();
    await vi.advanceTimersByTimeAsync(0);
    expect(fetchActivity).toHaveBeenCalledTimes(1);

    h.setVisible(false);
    await vi.advanceTimersByTimeAsync(14_999);
    expect(fetchActivity).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(1);
    expect(fetchActivity).toHaveBeenCalledTimes(2);

    await vi.advanceTimersByTimeAsync(5_000);
    h.setVisible(true);
    await vi.advanceTimersByTimeAsync(0);
    expect(fetchActivity).toHaveBeenCalledTimes(3);
    await vi.advanceTimersByTimeAsync(3_000);
    expect(fetchActivity).toHaveBeenCalledTimes(4);
    poller.stop();
  });

  it('sends the cursor as `after` and advances it to the last seq', async () => {
    const h = harness();
    const fetchActivity = vi
      .fn()
      .mockResolvedValueOnce(page(1, 2, 3))
      .mockResolvedValueOnce(page(4))
      .mockResolvedValue(page());
    const onEntries = vi.fn();
    const poller = createActivityPoller({ fetchActivity, onEntries, ...h });
    poller.start();
    await vi.advanceTimersByTimeAsync(0);
    expect(fetchActivity).toHaveBeenLastCalledWith(0);
    expect(poller.cursor()).toBe(3);

    await vi.advanceTimersByTimeAsync(3_000);
    expect(fetchActivity).toHaveBeenLastCalledWith(3);
    expect(poller.cursor()).toBe(4);

    await vi.advanceTimersByTimeAsync(3_000);
    expect(fetchActivity).toHaveBeenLastCalledWith(4);
    expect(onEntries).toHaveBeenCalledTimes(2);
    expect(onEntries.mock.calls[0]![0].map((e: PaperActivityEntry) => e.seq)).toEqual([1, 2, 3]);
    poller.stop();
  });

  it('keeps the cursor and stays quiet when nothing is new', async () => {
    const h = harness();
    const fetchActivity = vi
      .fn()
      .mockResolvedValueOnce(page(5))
      .mockResolvedValue({ entries: [], nextCursor: 5 });
    const onEntries = vi.fn();
    const poller = createActivityPoller({ fetchActivity, onEntries, ...h });
    poller.start();
    await vi.advanceTimersByTimeAsync(0);
    await vi.advanceTimersByTimeAsync(9_000);
    expect(poller.cursor()).toBe(5);
    expect(onEntries).toHaveBeenCalledTimes(1);
    poller.stop();
  });

  it('drains a full page straight away instead of waiting for the next tick', async () => {
    const h = harness();
    const fetchActivity = vi
      .fn()
      .mockResolvedValueOnce(page(1, 2))
      .mockResolvedValueOnce(page(3, 4))
      .mockResolvedValueOnce(page(5));
    const poller = createActivityPoller({
      fetchActivity,
      onEntries: vi.fn(),
      pageLimit: 2,
      ...h,
    });
    poller.start();
    await vi.advanceTimersByTimeAsync(0);
    expect(fetchActivity.mock.calls.map((c) => c[0])).toEqual([0, 2, 4]);
    expect(poller.cursor()).toBe(5);
    poller.stop();
  });

  it('never overlaps requests while one is in flight', async () => {
    const h = harness();
    let resolve!: (v: PaperActivityResponse) => void;
    const fetchActivity = vi
      .fn()
      .mockImplementation(() => new Promise<PaperActivityResponse>((r) => (resolve = r)));
    const poller = createActivityPoller({ fetchActivity, onEntries: vi.fn(), ...h });
    poller.start();
    await vi.advanceTimersByTimeAsync(10_000);
    expect(fetchActivity).toHaveBeenCalledTimes(1);

    // A visibility flip mid-request must not start a second one either.
    h.setVisible(false);
    h.setVisible(true);
    expect(fetchActivity).toHaveBeenCalledTimes(1);

    resolve(page());
    await vi.advanceTimersByTimeAsync(3_000);
    expect(fetchActivity).toHaveBeenCalledTimes(2);
    poller.stop();
  });

  it('survives a failing request and reports it', async () => {
    const h = harness();
    const boom = new Error('network');
    const fetchActivity = vi.fn().mockRejectedValueOnce(boom).mockResolvedValue(page(1));
    const onError = vi.fn();
    const onEntries = vi.fn();
    const poller = createActivityPoller({ fetchActivity, onEntries, onError, ...h });
    poller.start();
    await vi.advanceTimersByTimeAsync(0);
    expect(onError).toHaveBeenCalledWith(boom);
    expect(poller.cursor()).toBe(0);

    await vi.advanceTimersByTimeAsync(3_000);
    expect(onEntries).toHaveBeenCalledTimes(1);
    expect(poller.cursor()).toBe(1);
    poller.stop();
  });

  it('stop() clears the timer, unsubscribes, and drops a response still in flight', async () => {
    const h = harness();
    let resolve!: (v: PaperActivityResponse) => void;
    const fetchActivity = vi
      .fn()
      .mockImplementation(() => new Promise<PaperActivityResponse>((r) => (resolve = r)));
    const onEntries = vi.fn();
    const poller = createActivityPoller({ fetchActivity, onEntries, ...h });
    poller.start();
    await vi.advanceTimersByTimeAsync(0);
    poller.stop();
    expect(h.unsubscribe).toHaveBeenCalledOnce();
    expect(h.hasListener()).toBe(false);

    resolve(page(9));
    await vi.advanceTimersByTimeAsync(60_000);
    expect(onEntries).not.toHaveBeenCalled();
    expect(poller.cursor()).toBe(0);
    expect(fetchActivity).toHaveBeenCalledTimes(1);
  });

  it('stop() then no further polls', async () => {
    const h = harness();
    const fetchActivity = vi.fn().mockResolvedValue(page());
    const poller = createActivityPoller({ fetchActivity, onEntries: vi.fn(), ...h });
    poller.start();
    await vi.advanceTimersByTimeAsync(3_000);
    const calls = fetchActivity.mock.calls.length;
    poller.stop();
    await vi.advanceTimersByTimeAsync(60_000);
    expect(fetchActivity).toHaveBeenCalledTimes(calls);
  });

  it('resumes from a session cursor after a restart', async () => {
    const h = harness();
    const first = vi.fn().mockResolvedValue(page(1, 2));
    const a = createActivityPoller({
      fetchActivity: first,
      onEntries: vi.fn(),
      cursorStore: sessionCursorStore('user_1'),
      ...h,
    });
    a.start();
    await vi.advanceTimersByTimeAsync(0);
    a.stop();

    const second = vi.fn().mockResolvedValue(page());
    const b = createActivityPoller({
      fetchActivity: second,
      onEntries: vi.fn(),
      cursorStore: sessionCursorStore('user_1'),
      ...h,
    });
    b.start();
    await vi.advanceTimersByTimeAsync(0);
    expect(second).toHaveBeenCalledWith(2);
    b.stop();

    // A different account does not inherit that cursor.
    expect(sessionCursorStore('user_2').get()).toBe(0);
  });

  it('memoryCursorStore starts where it is told', () => {
    expect(memoryCursorStore(7).get()).toBe(7);
  });
});
