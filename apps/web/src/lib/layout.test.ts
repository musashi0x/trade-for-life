import { beforeEach, describe, expect, it } from 'vitest';
import type { StorageLike } from '@/lib/storage/persistence';
import {
  FOCUS_PANE,
  RESULT_LIST_MIN_WIDTH,
  TRIAGE_PANE,
  clampPaneWidth,
  paneWidthStore,
  parsePaneWidth,
  readPaneWidth,
  writePaneWidth,
  type PaneSpec,
} from './layout';

/** In-memory storage with an optional failure, standing in for localStorage. */
function memoryStorage(initial?: string, fail?: Error): StorageLike & { value: string | null } {
  return {
    value: initial ?? null,
    getItem() {
      if (fail) throw fail;
      return this.value;
    },
    setItem(_key, value) {
      if (fail) throw fail;
      this.value = value;
    },
    removeItem() {
      this.value = null;
    },
  };
}

describe('clampPaneWidth', () => {
  it('holds each pane to its own bounds', () => {
    for (const pane of [TRIAGE_PANE, FOCUS_PANE]) {
      expect(clampPaneWidth(pane, pane.min - 200)).toBe(pane.min);
      expect(clampPaneWidth(pane, pane.max + 200)).toBe(pane.max);
      expect(clampPaneWidth(pane, pane.defaultWidth)).toBe(pane.defaultWidth);
    }
  });

  it('rounds to whole pixels, since a drag reports fractions', () => {
    expect(clampPaneWidth(FOCUS_PANE, 499.6)).toBe(500);
  });

  it('falls back rather than propagating a non-finite width', () => {
    expect(clampPaneWidth(FOCUS_PANE, Number.NaN)).toBe(FOCUS_PANE.defaultWidth);
    expect(clampPaneWidth(TRIAGE_PANE, Number.POSITIVE_INFINITY)).toBe(TRIAGE_PANE.defaultWidth);
  });

  it('leaves the result list its minimum once the sibling pane is accounted for', () => {
    const container = 1280;
    const sibling = TRIAGE_PANE.defaultWidth;
    const available = container - sibling - RESULT_LIST_MIN_WIDTH;

    expect(clampPaneWidth(FOCUS_PANE, FOCUS_PANE.max, container, sibling)).toBe(available);
    // A wider sibling leaves this pane less room.
    expect(clampPaneWidth(FOCUS_PANE, FOCUS_PANE.max, container, sibling + 100)).toBe(
      available - 100,
    );
  });

  it('is still capped by the pane maximum on a very wide screen', () => {
    expect(clampPaneWidth(FOCUS_PANE, FOCUS_PANE.max + 500, 4000, 300)).toBe(FOCUS_PANE.max);
  });

  it('keeps the floor on a container too narrow to satisfy every minimum', () => {
    expect(clampPaneWidth(FOCUS_PANE, 500, 700, 300)).toBe(FOCUS_PANE.min);
  });
});

describe('parsePaneWidth', () => {
  it('reads a stored pixel value', () => {
    expect(parsePaneWidth(FOCUS_PANE, '540')).toBe(540);
  });

  it('clamps a stored value written under different bounds', () => {
    expect(parsePaneWidth(TRIAGE_PANE, String(TRIAGE_PANE.max + 1000))).toBe(TRIAGE_PANE.max);
  });

  it('falls back on absent or unparseable values', () => {
    expect(parsePaneWidth(FOCUS_PANE, null)).toBe(FOCUS_PANE.defaultWidth);
    expect(parsePaneWidth(FOCUS_PANE, 'wide')).toBe(FOCUS_PANE.defaultWidth);
    expect(parsePaneWidth(FOCUS_PANE, '')).toBe(FOCUS_PANE.defaultWidth);
  });
});

describe('readPaneWidth / writePaneWidth', () => {
  it('round-trips through storage under the pane’s own key', () => {
    const storage = memoryStorage();
    writePaneWidth(TRIAGE_PANE, storage, 340);
    expect(storage.value).toBe('340');
    expect(readPaneWidth(TRIAGE_PANE, storage)).toBe(340);
  });

  it('gives the two panes distinct storage keys', () => {
    expect(TRIAGE_PANE.storageKey).not.toBe(FOCUS_PANE.storageKey);
    expect(TRIAGE_PANE.cssVariable).not.toBe(FOCUS_PANE.cssVariable);
  });

  it('clamps on the way in, so a bad write cannot persist', () => {
    const storage = memoryStorage();
    writePaneWidth(FOCUS_PANE, storage, 5000);
    expect(readPaneWidth(FOCUS_PANE, storage)).toBe(FOCUS_PANE.max);
  });

  it('falls back to the default when storage is missing or throws', () => {
    expect(readPaneWidth(FOCUS_PANE, null)).toBe(FOCUS_PANE.defaultWidth);
    expect(readPaneWidth(FOCUS_PANE, memoryStorage(undefined, new Error('blocked')))).toBe(
      FOCUS_PANE.defaultWidth,
    );
  });

  it('swallows write failures — the pane still resizes for this session', () => {
    const failing = memoryStorage(undefined, new Error('full'));
    expect(() => writePaneWidth(FOCUS_PANE, failing, 400)).not.toThrow();
    expect(() => writePaneWidth(FOCUS_PANE, null, 400)).not.toThrow();
  });
});

describe('paneWidthStore', () => {
  beforeEach(() => {
    paneWidthStore(TRIAGE_PANE).reset();
    paneWidthStore(FOCUS_PANE).reset();
  });

  it('returns one store per pane, and the same instance on every call', () => {
    expect(paneWidthStore(FOCUS_PANE)).toBe(paneWidthStore(FOCUS_PANE));
    expect(paneWidthStore(FOCUS_PANE)).not.toBe(paneWidthStore(TRIAGE_PANE));
  });

  it('serves the pane default until a width is chosen', () => {
    const store = paneWidthStore(TRIAGE_PANE);
    expect(store.getSnapshot()).toBe(TRIAGE_PANE.defaultWidth);
    expect(store.getServerSnapshot()).toBe(TRIAGE_PANE.defaultWidth);
  });

  it('clamps and notifies subscribers on a change', () => {
    const store = paneWidthStore(FOCUS_PANE);
    let notifications = 0;
    const unsubscribe = store.subscribe(() => {
      notifications += 1;
    });

    store.set(FOCUS_PANE.max + 400);
    expect(store.getSnapshot()).toBe(FOCUS_PANE.max);
    expect(notifications).toBe(1);

    // The same width again is not a change — re-notifying would re-render every consumer.
    store.set(FOCUS_PANE.max);
    expect(notifications).toBe(1);

    unsubscribe();
    store.set(FOCUS_PANE.min);
    expect(notifications).toBe(1);
  });

  it('keeps the panes independent', () => {
    paneWidthStore(FOCUS_PANE).set(600);
    expect(paneWidthStore(TRIAGE_PANE).getSnapshot()).toBe(TRIAGE_PANE.defaultWidth);
  });

  it('registers a pane it has not seen before', () => {
    const custom: PaneSpec = {
      storageKey: 'tfl.layout.test',
      cssVariable: '--test-width',
      defaultWidth: 200,
      min: 100,
      max: 400,
      edge: 'right',
      label: 'Resize test pane',
    };
    expect(paneWidthStore(custom).getSnapshot()).toBe(200);
  });
});
