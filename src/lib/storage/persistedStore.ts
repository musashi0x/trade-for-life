import type { PersistedState } from '@/types';
import { defaultState, loadState, saveState } from './persistence';

export interface StoreSnapshot {
  state: PersistedState;
  /** Set when loading or saving failed, so the UI can surface it once. */
  problem: string | null;
}

/**
 * An external store for the persisted watchlist and settings.
 *
 * localStorage genuinely is external state, so React reads it through
 * `useSyncExternalStore` rather than through an effect that calls `setState`. That also
 * gives a correct server snapshot: during SSR there is no storage, so the server sees
 * defaults and hydration matches.
 */
class PersistedStore {
  private snapshot: StoreSnapshot = { state: defaultState(), problem: null };
  private serverSnapshot: StoreSnapshot = { state: defaultState(), problem: null };
  private listeners = new Set<() => void>();
  private hydrated = false;

  subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener);
    this.hydrate();
    return () => {
      this.listeners.delete(listener);
    };
  };

  getSnapshot = (): StoreSnapshot => {
    // Hydrating on first read keeps the very first client render in sync with storage
    // instead of flashing defaults and then correcting.
    this.hydrate();
    return this.snapshot;
  };

  getServerSnapshot = (): StoreSnapshot => this.serverSnapshot;

  private hydrate(): void {
    if (this.hydrated || typeof window === 'undefined') return;
    this.hydrated = true;

    const outcome = loadState();
    this.snapshot = {
      state: outcome.state,
      problem:
        outcome.status === 'corrupt' || outcome.status === 'unsupported-version'
          ? outcome.message
          : null,
    };
  }

  private emit(): void {
    for (const listener of this.listeners) listener();
  }

  /** Applies an update and persists it, recording rather than throwing on write failure. */
  update(updater: (current: PersistedState) => PersistedState): void {
    this.hydrate();

    const next = updater(this.snapshot.state);
    if (next === this.snapshot.state) return;

    const outcome = saveState(next);
    this.snapshot = { state: next, problem: outcome.ok ? null : outcome.message };
    this.emit();
  }

  clearProblem(): void {
    if (this.snapshot.problem === null) return;
    this.snapshot = { ...this.snapshot, problem: null };
    this.emit();
  }

  /** Test seam: resets in-memory state without touching storage. */
  reset(state: PersistedState = defaultState()): void {
    this.hydrated = true;
    this.snapshot = { state, problem: null };
    this.emit();
  }
}

export const persistedStore = new PersistedStore();
