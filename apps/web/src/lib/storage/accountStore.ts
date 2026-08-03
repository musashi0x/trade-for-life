import type { PersistedState, ScannerSettings } from '@/types';
import { defaultState, loadState, saveState } from './persistence';

/**
 * Where the watchlist and settings live.
 *
 * `anonymous` is localStorage and works with no account at all — that is a supported mode,
 * not a degraded one. `account` is the backend, shared across a user's devices.
 */
export type StorageMode = 'anonymous' | 'account';

/** The backend surface the account mode needs. `AccountClient` satisfies it. */
export interface RemoteBackend {
  watchlist(): Promise<{ symbols: string[] }>;
  settings(): Promise<{ settings: ScannerSettings; saved: boolean }>;
  addWatchlistSymbol(symbol: string): Promise<{ symbols: string[] }>;
  removeWatchlistSymbol(symbol: string): Promise<{ symbols: string[] }>;
  replaceWatchlist(symbols: string[]): Promise<{ symbols: string[] }>;
  saveSettings(settings: ScannerSettings): Promise<{ settings: ScannerSettings }>;
}

export interface AccountSnapshot {
  state: PersistedState;
  /** Set when a load or a write failed, so the UI can surface it once. */
  problem: string | null;
  mode: StorageMode;
  /** True while the account's state is being loaded for the first time. */
  loading: boolean;
  /**
   * True when the account has never saved settings, which is what the first-sign-in
   * migration prompt keys off. Meaningless in anonymous mode.
   */
  accountEmpty: boolean;
}

type Listener = () => void;

/**
 * The single store the app reads its watchlist and settings from, in either mode.
 *
 * Reads are synchronous against an in-memory snapshot so the scan and alert paths — which
 * consult settings on every symbol — never await. Writes are optimistic: the snapshot moves
 * immediately and the backend catches up, because a watchlist star that waits for a round
 * trip feels broken even when it is working.
 *
 * A failed write reverts the snapshot and records a message. Leaving the optimistic value
 * in place would show a user a watchlist their account does not have, which they would only
 * discover on their next device.
 */
class AccountStore {
  private snapshot: AccountSnapshot = {
    state: defaultState(),
    problem: null,
    mode: 'anonymous',
    loading: false,
    accountEmpty: false,
  };

  private readonly serverSnapshot: AccountSnapshot = { ...this.snapshot };
  private listeners = new Set<Listener>();
  private hydrated = false;
  private remote: RemoteBackend | null = null;

  /**
   * Rising counter identifying the current backend. A response from a backend that is no
   * longer active is discarded: signing out mid-request must not repopulate the snapshot
   * with the account's data.
   */
  private generation = 0;

  /** Writes that failed and should be retried when the backend answers again. */
  private pending: PersistedState | null = null;

  subscribe = (listener: Listener): (() => void) => {
    this.listeners.add(listener);
    this.hydrateLocal();
    return () => {
      this.listeners.delete(listener);
    };
  };

  getSnapshot = (): AccountSnapshot => {
    this.hydrateLocal();
    return this.snapshot;
  };

  getServerSnapshot = (): AccountSnapshot => this.serverSnapshot;

  /** Reads localStorage once, so the first client render matches what is stored. */
  private hydrateLocal(): void {
    if (this.hydrated || typeof window === 'undefined') return;
    this.hydrated = true;

    const outcome = loadState();
    this.snapshot = {
      ...this.snapshot,
      state: outcome.state,
      problem:
        outcome.status === 'corrupt' || outcome.status === 'unsupported-version'
          ? outcome.message
          : null,
    };
  }

  private set(patch: Partial<AccountSnapshot>): void {
    this.snapshot = { ...this.snapshot, ...patch };
    for (const listener of this.listeners) listener();
  }

  /** The state held locally, which the migration prompt uploads. */
  localState(): PersistedState {
    this.hydrateLocal();
    return this.snapshot.mode === 'anonymous' ? this.snapshot.state : loadState().state;
  }

  /**
   * Switches to localStorage, used on sign-out.
   *
   * The local copy is re-read rather than kept from the account: those are different sets,
   * and carrying the account's watchlist into anonymous mode would silently write another
   * user's list onto this device.
   */
  useAnonymous(): void {
    this.generation += 1;
    this.remote = null;
    this.pending = null;

    const outcome = loadState();
    this.set({
      mode: 'anonymous',
      state: outcome.state,
      loading: false,
      accountEmpty: false,
      problem: null,
    });
  }

  /** Switches to the account backend and loads its state. */
  async useAccount(remote: RemoteBackend): Promise<void> {
    this.generation += 1;
    const generation = this.generation;
    this.remote = remote;
    this.pending = null;

    this.set({ mode: 'account', loading: true, problem: null });

    try {
      const [watchlist, settings] = await Promise.all([remote.watchlist(), remote.settings()]);
      if (generation !== this.generation) return;

      this.set({
        state: {
          version: this.snapshot.state.version,
          symbols: watchlist.symbols,
          settings: settings.settings,
        },
        loading: false,
        // The account has saved nothing, so this is a first sign-in and the local state is
        // worth offering to upload.
        accountEmpty: !settings.saved && watchlist.symbols.length === 0,
        problem: null,
      });
    } catch (error) {
      if (generation !== this.generation) return;
      this.set({
        loading: false,
        problem: `Could not load your account: ${message(error)}`,
      });
    }
  }

  /**
   * Applies an update optimistically and persists it.
   *
   * The snapshot moves first and is reverted if the write fails, so the common case is
   * instant and the failure case is honest rather than silent.
   */
  update(updater: (current: PersistedState) => PersistedState): void {
    this.hydrateLocal();

    const previous = this.snapshot.state;
    const next = updater(previous);
    if (next === previous) return;

    this.set({ state: next, problem: null });

    if (this.snapshot.mode === 'anonymous') {
      const outcome = saveState(next);
      if (!outcome.ok) this.set({ problem: outcome.message });
      return;
    }

    void this.persistRemote(previous, next);
  }

  /** Sends one update to the backend, reverting the snapshot when it fails. */
  private async persistRemote(previous: PersistedState, next: PersistedState): Promise<void> {
    const remote = this.remote;
    const generation = this.generation;
    if (!remote) return;

    try {
      await writeDiff(remote, previous, next);
      if (generation !== this.generation) return;
      this.pending = null;
    } catch (error) {
      if (generation !== this.generation) return;

      // Revert to what the account actually holds. The rejected state is kept as pending so
      // an edit made while the backend was unreachable is not simply lost — the next
      // successful sync replays it.
      this.pending = next;
      this.set({
        state: previous,
        problem: `That change was not saved: ${message(error)}`,
      });
    }
  }

  /**
   * Re-sends the last rejected write.
   *
   * Called when the app regains focus, which is the cheapest reliable signal that a device
   * that was offline may be online again.
   */
  async retryPending(): Promise<void> {
    const remote = this.remote;
    const pending = this.pending;
    if (!remote || !pending || this.snapshot.mode !== 'account') return;

    const generation = this.generation;
    try {
      await writeDiff(remote, this.snapshot.state, pending);
      if (generation !== this.generation) return;
      this.pending = null;
      this.set({ state: pending, problem: null });
    } catch {
      // Still failing. Left pending for the next attempt rather than surfaced again, which
      // would repeat a message the user has already seen.
    }
  }

  /**
   * Reloads from the backend, discarding local edits in favour of what the server holds.
   *
   * This is the last-write-wins rule made concrete: the server is the authority, and a
   * device that has been idle adopts whatever another device wrote rather than merging.
   * Merging two watchlists silently resurrects symbols a user deleted elsewhere.
   */
  async refreshFromAccount(): Promise<void> {
    const remote = this.remote;
    if (!remote || this.snapshot.mode !== 'account') return;

    // A pending write is a local edit that never reached the server; replaying it before
    // refreshing is what keeps an offline edit from being erased by the refresh.
    await this.retryPending();

    const generation = this.generation;
    try {
      const [watchlist, settings] = await Promise.all([remote.watchlist(), remote.settings()]);
      if (generation !== this.generation) return;
      this.set({
        state: {
          version: this.snapshot.state.version,
          symbols: watchlist.symbols,
          settings: settings.settings,
        },
        problem: null,
      });
    } catch {
      // A failed refresh leaves the last known state in place; it is stale, not wrong.
    }
  }

  /** Uploads the given state to the account, used by the first-sign-in migration. */
  async uploadToAccount(state: PersistedState): Promise<{ ok: true } | { ok: false; message: string }> {
    const remote = this.remote;
    if (!remote || this.snapshot.mode !== 'account') {
      return { ok: false, message: 'You are not signed in.' };
    }

    const generation = this.generation;
    try {
      const [watchlist, settings] = [
        await remote.replaceWatchlist(state.symbols),
        await remote.saveSettings(state.settings),
      ];
      if (generation !== this.generation) return { ok: false, message: 'Signed out mid-upload.' };

      this.set({
        state: {
          version: state.version,
          symbols: watchlist.symbols,
          settings: settings.settings,
        },
        accountEmpty: false,
        problem: null,
      });
      return { ok: true };
    } catch (error) {
      return { ok: false, message: message(error) };
    }
  }

  clearProblem(): void {
    if (this.snapshot.problem === null) return;
    this.set({ problem: null });
  }

  /** Test seam: resets in-memory state without touching storage. */
  reset(state: PersistedState = defaultState()): void {
    this.hydrated = true;
    this.generation += 1;
    this.remote = null;
    this.pending = null;
    this.snapshot = {
      state,
      problem: null,
      mode: 'anonymous',
      loading: false,
      accountEmpty: false,
    };
    for (const listener of this.listeners) listener();
  }

  /** Test seam: whether an edit is waiting to be replayed. */
  hasPending(): boolean {
    return this.pending !== null;
  }
}

/**
 * Sends the smallest write that expresses the change.
 *
 * A single star toggle becomes the single-symbol endpoint rather than a whole-list replace,
 * because that is the one the server can answer with its cap conflict — a replace would
 * either silently truncate or reject the entire list.
 */
async function writeDiff(
  remote: RemoteBackend,
  previous: PersistedState,
  next: PersistedState,
): Promise<void> {
  if (previous.settings !== next.settings) {
    await remote.saveSettings(next.settings);
  }

  if (previous.symbols === next.symbols) return;

  const before = new Set(previous.symbols);
  const after = new Set(next.symbols);
  const added = next.symbols.filter((s) => !before.has(s));
  const removed = previous.symbols.filter((s) => !after.has(s));

  if (added.length === 1 && removed.length === 0) {
    await remote.addWatchlistSymbol(added[0]!);
    return;
  }
  if (removed.length === 1 && added.length === 0) {
    await remote.removeWatchlistSymbol(removed[0]!);
    return;
  }
  if (added.length > 0 || removed.length > 0) {
    await remote.replaceWatchlist(next.symbols);
  }
}

function message(error: unknown): string {
  return error instanceof Error ? error.message : 'the request failed';
}

export const accountStore = new AccountStore();
