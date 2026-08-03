import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { accountStore, type RemoteBackend } from './accountStore';
import { defaultState } from './persistence';
import { DEFAULT_SETTINGS, STORAGE_KEY } from '@/lib/constants';
import type { PersistedState, ScannerSettings } from '@/types';

/**
 * A backend holding state in memory, so a test can assert what actually reached it.
 *
 * It does not implement RemoteBackend directly: the interface's settings *reader* and this
 * fake's settings *field* want the same name. `backendFor` adapts between them.
 */
class FakeBackend {
  symbols: string[] = [];
  settings: ScannerSettings = { ...DEFAULT_SETTINGS };
  saved = false;
  failNextWrite: string | null = null;
  calls: string[] = [];

  private reject(): never {
    const message = this.failNextWrite!;
    this.failNextWrite = null;
    throw new Error(message);
  }

  async watchlist() {
    this.calls.push('watchlist');
    return { symbols: [...this.symbols] };
  }

  async settings_() {
    return { settings: this.settings, saved: this.saved };
  }

  // Named to match the interface; the alias above keeps the field and method apart.
  async settingsResponse() {
    return this.settings_();
  }

  async addWatchlistSymbol(symbol: string) {
    this.calls.push(`add:${symbol}`);
    if (this.failNextWrite) this.reject();
    if (!this.symbols.includes(symbol)) this.symbols.push(symbol);
    return { symbols: [...this.symbols] };
  }

  async removeWatchlistSymbol(symbol: string) {
    this.calls.push(`remove:${symbol}`);
    if (this.failNextWrite) this.reject();
    this.symbols = this.symbols.filter((s) => s !== symbol);
    return { symbols: [...this.symbols] };
  }

  async replaceWatchlist(symbols: string[]) {
    this.calls.push(`replace:${symbols.join(',')}`);
    if (this.failNextWrite) this.reject();
    this.symbols = [...symbols];
    return { symbols: [...this.symbols] };
  }

  async saveSettings(settings: ScannerSettings) {
    this.calls.push('saveSettings');
    if (this.failNextWrite) this.reject();
    this.settings = settings;
    this.saved = true;
    return { settings };
  }
}

// The interface names the settings reader `settings`, which collides with the field above.
function backendFor(fake: FakeBackend): RemoteBackend {
  return {
    watchlist: () => fake.watchlist(),
    settings: () => {
      fake.calls.push('settings');
      return fake.settingsResponse();
    },
    addWatchlistSymbol: (s) => fake.addWatchlistSymbol(s),
    removeWatchlistSymbol: (s) => fake.removeWatchlistSymbol(s),
    replaceWatchlist: (s) => fake.replaceWatchlist(s),
    saveSettings: (s) => fake.saveSettings(s),
  };
}

function withSymbols(symbols: string[]): PersistedState {
  return { ...defaultState(), symbols };
}

/**
 * The suite runs in the node environment, so `window.localStorage` has to be supplied.
 * Installing it here rather than adding an injection seam keeps the production store
 * reading storage exactly the way it does in a browser.
 */
function installBrowserStorage(): Map<string, string> {
  const entries = new Map<string, string>();
  const storage = {
    getItem: (key: string) => entries.get(key) ?? null,
    setItem: (key: string, value: string) => void entries.set(key, value),
    removeItem: (key: string) => void entries.delete(key),
  };
  (globalThis as { window?: unknown }).window = { localStorage: storage };
  (globalThis as { localStorage?: unknown }).localStorage = storage;
  return entries;
}

describe('accountStore', () => {
  let stored: Map<string, string>;

  beforeEach(() => {
    stored = installBrowserStorage();
    accountStore.reset();
  });

  afterEach(() => {
    vi.restoreAllMocks();
    delete (globalThis as { window?: unknown }).window;
    delete (globalThis as { localStorage?: unknown }).localStorage;
  });

  it('writes to localStorage when anonymous', () => {
    accountStore.useAnonymous();
    accountStore.update((state) => ({ ...state, symbols: ['BTCUSDT'] }));

    expect(accountStore.getSnapshot().mode).toBe('anonymous');
    expect(accountStore.getSnapshot().state.symbols).toEqual(['BTCUSDT']);
    expect(JSON.parse(stored.get(STORAGE_KEY)!).symbols).toEqual(['BTCUSDT']);
  });

  it('loads the account state on sign-in and stops using localStorage', async () => {
    stored.set(STORAGE_KEY, JSON.stringify(withSymbols(['LOCALUSDT'])));
    accountStore.reset(withSymbols(['LOCALUSDT']));

    const fake = new FakeBackend();
    fake.symbols = ['ACCOUNTUSDT'];
    fake.saved = true;

    await accountStore.useAccount(backendFor(fake));

    expect(accountStore.getSnapshot().mode).toBe('account');
    expect(accountStore.getSnapshot().state.symbols).toEqual(['ACCOUNTUSDT']);

    accountStore.update((state) => ({ ...state, symbols: [...state.symbols, 'ETHUSDT'] }));
    await vi.waitFor(() => expect(fake.symbols).toContain('ETHUSDT'));

    // The device's own copy is untouched, so signing out finds it where it was.
    expect(JSON.parse(stored.get(STORAGE_KEY)!).symbols).toEqual(['LOCALUSDT']);
  });

  // Signing out must not leave another account's watchlist on screen or on the device.
  it('returns to the local watchlist on sign-out', async () => {
    stored.set(STORAGE_KEY, JSON.stringify(withSymbols(['LOCALUSDT'])));

    const fake = new FakeBackend();
    fake.symbols = ['ACCOUNTUSDT'];
    await accountStore.useAccount(backendFor(fake));
    expect(accountStore.getSnapshot().state.symbols).toEqual(['ACCOUNTUSDT']);

    accountStore.useAnonymous();
    expect(accountStore.getSnapshot().state.symbols).toEqual(['LOCALUSDT']);
  });

  it('applies an edit immediately, before the backend answers', async () => {
    const fake = new FakeBackend();
    fake.saved = true;
    let release: (() => void) | null = null;
    const remote = {
      ...backendFor(fake),
      addWatchlistSymbol: async (symbol: string) => {
        await new Promise<void>((r) => {
          release = r;
        });
        return fake.addWatchlistSymbol(symbol);
      },
    };

    await accountStore.useAccount(remote);
    accountStore.update((state) => ({ ...state, symbols: ['BTCUSDT'] }));

    // The snapshot has already moved while the request is still in flight.
    expect(accountStore.getSnapshot().state.symbols).toEqual(['BTCUSDT']);

    await vi.waitFor(() => expect(release).not.toBeNull());
    release!();
    await vi.waitFor(() => expect(fake.symbols).toEqual(['BTCUSDT']));
  });

  // Leaving a rejected edit on screen shows a watchlist the account does not have, which
  // the user would only discover on their next device.
  it('reverts and reports when a write fails', async () => {
    const fake = new FakeBackend();
    fake.symbols = ['BTCUSDT'];
    fake.saved = true;
    await accountStore.useAccount(backendFor(fake));

    fake.failNextWrite = 'the watchlist is full';
    accountStore.update((state) => ({ ...state, symbols: [...state.symbols, 'ETHUSDT'] }));

    await vi.waitFor(() => expect(accountStore.getSnapshot().problem).not.toBeNull());
    expect(accountStore.getSnapshot().state.symbols).toEqual(['BTCUSDT']);
    expect(accountStore.getSnapshot().problem).toContain('the watchlist is full');
  });

  // An edit made while the backend was unreachable is not simply lost.
  it('replays a failed edit on the next refresh', async () => {
    const fake = new FakeBackend();
    fake.saved = true;
    await accountStore.useAccount(backendFor(fake));

    fake.failNextWrite = 'network down';
    accountStore.update((state) => ({ ...state, symbols: ['BTCUSDT'] }));
    await vi.waitFor(() => expect(accountStore.hasPending()).toBe(true));

    await accountStore.refreshFromAccount();

    expect(fake.symbols).toEqual(['BTCUSDT']);
    expect(accountStore.hasPending()).toBe(false);
    expect(accountStore.getSnapshot().state.symbols).toEqual(['BTCUSDT']);
  });

  // Last write wins on the server: an idle device adopts what another device wrote rather
  // than merging, which would resurrect symbols the user deleted elsewhere.
  it('adopts the server state on refresh', async () => {
    const fake = new FakeBackend();
    fake.symbols = ['BTCUSDT'];
    fake.saved = true;
    await accountStore.useAccount(backendFor(fake));

    // Another device replaces the list.
    fake.symbols = ['SOLUSDT'];
    await accountStore.refreshFromAccount();

    expect(accountStore.getSnapshot().state.symbols).toEqual(['SOLUSDT']);
  });

  it('sends the single-symbol endpoint for a single toggle', async () => {
    const fake = new FakeBackend();
    fake.symbols = ['BTCUSDT'];
    fake.saved = true;
    await accountStore.useAccount(backendFor(fake));
    fake.calls.length = 0;

    accountStore.update((state) => ({ ...state, symbols: [...state.symbols, 'ETHUSDT'] }));
    await vi.waitFor(() => expect(fake.calls).toContain('add:ETHUSDT'));

    accountStore.update((state) => ({ ...state, symbols: ['ETHUSDT'] }));
    await vi.waitFor(() => expect(fake.calls).toContain('remove:BTCUSDT'));

    // A bulk change — an import — is one replace rather than a burst of single writes.
    accountStore.update((state) => ({ ...state, symbols: ['AAAUSDT', 'BBBUSDT', 'CCCUSDT'] }));
    await vi.waitFor(() =>
      expect(fake.calls.some((c) => c.startsWith('replace:'))).toBe(true),
    );
  });

  it('reports an account with nothing saved, which is what the migration prompt keys off', async () => {
    const empty = new FakeBackend();
    await accountStore.useAccount(backendFor(empty));
    expect(accountStore.getSnapshot().accountEmpty).toBe(true);

    const populated = new FakeBackend();
    populated.symbols = ['BTCUSDT'];
    populated.saved = true;
    await accountStore.useAccount(backendFor(populated));
    expect(accountStore.getSnapshot().accountEmpty).toBe(false);
  });

  it('uploads local state to the account and clears the empty flag', async () => {
    const fake = new FakeBackend();
    await accountStore.useAccount(backendFor(fake));

    const outcome = await accountStore.uploadToAccount(withSymbols(['BTCUSDT', 'ETHUSDT']));

    expect(outcome.ok).toBe(true);
    expect(fake.symbols).toEqual(['BTCUSDT', 'ETHUSDT']);
    expect(accountStore.getSnapshot().accountEmpty).toBe(false);
  });

  it('reports a failed upload rather than claiming success', async () => {
    const fake = new FakeBackend();
    await accountStore.useAccount(backendFor(fake));

    fake.failNextWrite = 'server said no';
    const outcome = await accountStore.uploadToAccount(withSymbols(['BTCUSDT']));

    expect(outcome).toEqual({ ok: false, message: 'server said no' });
    // Still empty, so the prompt stands and the user can retry.
    expect(accountStore.getSnapshot().accountEmpty).toBe(true);
  });

  // Signing out mid-request must not repopulate the snapshot with the account's data.
  it('discards a response from a backend that is no longer active', async () => {
    const fake = new FakeBackend();
    fake.symbols = ['ACCOUNTUSDT'];
    let release: (() => void) | null = null;

    const slow = {
      ...backendFor(fake),
      watchlist: async () => {
        await new Promise<void>((r) => {
          release = r;
        });
        return { symbols: [...fake.symbols] };
      },
    };

    const loading = accountStore.useAccount(slow);
    await vi.waitFor(() => expect(release).not.toBeNull());

    accountStore.useAnonymous();
    release!();
    await loading;

    expect(accountStore.getSnapshot().mode).toBe('anonymous');
    expect(accountStore.getSnapshot().state.symbols).not.toContain('ACCOUNTUSDT');
  });
});
