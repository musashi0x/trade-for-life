import type { StorageLike } from '@/lib/storage/persistence';

/**
 * Pane sizing.
 *
 * Like the theme, this is a property of the screen you are looking at rather than of the
 * account, so it stays out of `PersistedState` and never syncs to the backend — a 34"
 * monitor's column widths are not sensible on a laptop.
 */

export interface PaneSpec {
  /** localStorage key holding this pane's chosen width, in whole pixels. */
  storageKey: string;
  /** CSS custom property the grid track reads. */
  cssVariable: string;
  defaultWidth: number;
  min: number;
  max: number;
  /**
   * Which side of the pane the separator sits on, which is also what decides whether
   * dragging right grows or shrinks it.
   */
  edge: 'left' | 'right';
  /** Accessible name for the separator. */
  label: string;
}

/** The middle column is not resizable — it absorbs whatever the two side panes leave. */
export const RESULT_LIST_MIN_WIDTH = 360;

/** How far one arrow-key press moves a separator. */
export const PANE_WIDTH_STEP = 16;

export const TRIAGE_PANE: PaneSpec = {
  storageKey: 'tfl.layout.triageWidth',
  cssVariable: '--triage-width',
  // Matches the old fixed `minmax(240px,300px)` upper bound, so nothing moves on first load.
  defaultWidth: 300,
  min: 220,
  max: 560,
  edge: 'right',
  label: 'Resize triage panel',
};

export const FOCUS_PANE: PaneSpec = {
  storageKey: 'tfl.layout.focusWidth',
  cssVariable: '--focus-width',
  /** Matches the old fixed `minmax(300px,460px)` upper bound. */
  defaultWidth: 460,
  min: 300,
  max: 900,
  edge: 'left',
  label: 'Resize focus pane',
};

/**
 * Clamps to the pane's own bounds and, when the container width is known, to whatever is
 * left once the opposite pane and the result list keep their minimums. Without the second
 * clamp a drag on a narrow window can push the list to zero and strand the user with no rows.
 */
export function clampPaneWidth(
  spec: PaneSpec,
  px: number,
  containerWidth?: number,
  siblingWidth = 0,
): number {
  if (!Number.isFinite(px)) return spec.defaultWidth;

  let max = spec.max;
  if (typeof containerWidth === 'number' && Number.isFinite(containerWidth)) {
    const available = containerWidth - siblingWidth - RESULT_LIST_MIN_WIDTH;
    // On a container too narrow to satisfy every minimum, the floor wins: a pane below its
    // minimum is unreadable, and that layout belongs on the stacked (sub-`lg`) breakpoint
    // anyway, where the separators are not rendered.
    max = Math.max(spec.min, Math.min(spec.max, available));
  }

  return Math.round(Math.min(max, Math.max(spec.min, px)));
}

export function parsePaneWidth(spec: PaneSpec, raw: string | null): number {
  if (raw === null) return spec.defaultWidth;
  const parsed = Number.parseInt(raw, 10);
  return Number.isFinite(parsed) ? clampPaneWidth(spec, parsed) : spec.defaultWidth;
}

export function readPaneWidth(spec: PaneSpec, storage: StorageLike | null): number {
  if (!storage) return spec.defaultWidth;
  try {
    return parsePaneWidth(spec, storage.getItem(spec.storageKey));
  } catch {
    return spec.defaultWidth;
  }
}

/** Write failures are swallowed: the pane still resizes, it just will not survive a reload. */
export function writePaneWidth(spec: PaneSpec, storage: StorageLike | null, px: number): void {
  if (!storage) return;
  try {
    storage.setItem(spec.storageKey, String(clampPaneWidth(spec, px)));
  } catch {
    /* storage disabled or full */
  }
}

function browserStorage(): StorageLike | null {
  try {
    if (typeof window === 'undefined' || !window.localStorage) return null;
    return window.localStorage;
  } catch {
    return null;
  }
}

/**
 * An external store for one pane's chosen width, read through `useSyncExternalStore` for the
 * same reason the watchlist and the theme are: the value lives in `localStorage`, not React.
 *
 * It holds the width the *user* picked. Clamping against the container is done at paint time
 * by the hook, so narrowing the window to squeeze a pane does not overwrite the width the
 * user chose on a wide screen.
 */
export class PaneWidthStore {
  private snapshot: number;
  private listeners = new Set<() => void>();
  private hydrated = false;

  constructor(readonly spec: PaneSpec) {
    this.snapshot = spec.defaultWidth;
  }

  subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener);
    this.hydrate();
    return () => {
      this.listeners.delete(listener);
    };
  };

  getSnapshot = (): number => {
    this.hydrate();
    return this.snapshot;
  };

  getServerSnapshot = (): number => this.spec.defaultWidth;

  set(px: number): void {
    this.hydrate();
    const next = clampPaneWidth(this.spec, px);
    if (next === this.snapshot) return;
    this.snapshot = next;
    writePaneWidth(this.spec, browserStorage(), next);
    for (const listener of this.listeners) listener();
  }

  private hydrate(): void {
    if (this.hydrated || typeof window === 'undefined') return;
    this.hydrated = true;
    this.snapshot = readPaneWidth(this.spec, browserStorage());
  }

  /** Test seam: resets in-memory state without touching storage. */
  reset(): void {
    this.hydrated = false;
    this.snapshot = this.spec.defaultWidth;
  }
}

const stores = new Map<string, PaneWidthStore>();

/**
 * One store per pane, resolved by storage key.
 *
 * A registry rather than two exported singletons: `usePaneWidth` needs the *sibling* pane's
 * store to know how much room it may take, and looking that up by spec keeps the hook from
 * having to import a specific pane and hard-code the layout it lives in.
 */
export function paneWidthStore(spec: PaneSpec): PaneWidthStore {
  const existing = stores.get(spec.storageKey);
  if (existing) return existing;

  const created = new PaneWidthStore(spec);
  stores.set(spec.storageKey, created);
  return created;
}
