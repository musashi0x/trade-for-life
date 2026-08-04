/**
 * Theme preference.
 *
 * Deliberately *not* part of `PersistedState`: watchlist and scanner settings follow the
 * account (localStorage when anonymous, the backend once signed in), while the theme is a
 * property of the device you are looking at. Syncing it would mean a desktop set to light
 * silently repaints a phone at night.
 */

export type ThemePreference = 'system' | 'light' | 'dark';

/** What is actually painted — `system` is resolved against the OS before it reaches the DOM. */
export type ResolvedTheme = 'light' | 'dark';

export const THEME_STORAGE_KEY = 'tfl.theme';

export const DEFAULT_THEME_PREFERENCE: ThemePreference = 'system';

/** The theme assumed during SSR, before the OS preference is knowable. */
export const SERVER_THEME: ResolvedTheme = 'dark';

export const LIGHT_MEDIA_QUERY = '(prefers-color-scheme: light)';

/** The order the header toggle cycles through. */
export const THEME_CYCLE: readonly ThemePreference[] = ['system', 'light', 'dark'];

export interface ThemeSnapshot {
  preference: ThemePreference;
  resolved: ResolvedTheme;
}

/** Anything unrecognised (including a value written by an older build) falls back. */
export function parseThemePreference(raw: unknown): ThemePreference {
  return raw === 'system' || raw === 'light' || raw === 'dark' ? raw : DEFAULT_THEME_PREFERENCE;
}

export function resolveTheme(preference: ThemePreference, prefersLight: boolean): ResolvedTheme {
  if (preference === 'system') return prefersLight ? 'light' : 'dark';
  return preference;
}

export function nextThemePreference(current: ThemePreference): ThemePreference {
  const index = THEME_CYCLE.indexOf(current);
  return THEME_CYCLE[(index + 1) % THEME_CYCLE.length] ?? DEFAULT_THEME_PREFERENCE;
}

export const themeLabel: Record<ThemePreference, string> = {
  system: 'System',
  light: 'Light',
  dark: 'Dark',
};

/**
 * The script inlined in `<head>`.
 *
 * It has to run before first paint, otherwise a light-theme user gets a full-frame flash of
 * the dark shell on every navigation. It duplicates `resolveTheme` because it cannot import
 * anything — keep the two in step.
 */
export const THEME_BOOTSTRAP_SCRIPT = `(function(){try{var s=localStorage.getItem('${THEME_STORAGE_KEY}');var t=(s==='light'||s==='dark')?s:(window.matchMedia('${LIGHT_MEDIA_QUERY}').matches?'light':'dark');document.documentElement.dataset.theme=t;}catch(e){}})();`;

function prefersLight(): boolean {
  if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return false;
  return window.matchMedia(LIGHT_MEDIA_QUERY).matches;
}

/**
 * An external store for the theme, read through `useSyncExternalStore` for the same reason
 * the watchlist is: `localStorage` and `matchMedia` are external state, not React state.
 */
class ThemeStore {
  private snapshot: ThemeSnapshot = {
    preference: DEFAULT_THEME_PREFERENCE,
    resolved: SERVER_THEME,
  };
  private readonly serverSnapshot: ThemeSnapshot = {
    preference: DEFAULT_THEME_PREFERENCE,
    resolved: SERVER_THEME,
  };
  private listeners = new Set<() => void>();
  private hydrated = false;
  private media: MediaQueryList | null = null;

  subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener);
    this.hydrate();
    return () => {
      this.listeners.delete(listener);
    };
  };

  getSnapshot = (): ThemeSnapshot => {
    this.hydrate();
    return this.snapshot;
  };

  getServerSnapshot = (): ThemeSnapshot => this.serverSnapshot;

  setPreference(preference: ThemePreference): void {
    this.hydrate();
    if (preference === this.snapshot.preference) return;

    // A failed write is not worth surfacing: the theme still applies for this session, and
    // the next load falls back to the OS preference.
    try {
      window.localStorage?.setItem(THEME_STORAGE_KEY, preference);
    } catch {
      /* storage disabled or full */
    }

    this.commit({ preference, resolved: resolveTheme(preference, prefersLight()) });
  }

  private hydrate(): void {
    if (this.hydrated || typeof window === 'undefined') return;
    this.hydrated = true;

    let stored: string | null = null;
    try {
      stored = window.localStorage?.getItem(THEME_STORAGE_KEY) ?? null;
    } catch {
      /* storage disabled */
    }

    const preference = parseThemePreference(stored);
    this.commit({ preference, resolved: resolveTheme(preference, prefersLight()) });
    this.watchSystem();
  }

  /**
   * Tracks the OS while the preference is `system`. The listener stays attached across
   * preference changes — an explicit light/dark choice simply ignores what it reports.
   */
  private watchSystem(): void {
    if (this.media !== null || typeof window.matchMedia !== 'function') return;

    this.media = window.matchMedia(LIGHT_MEDIA_QUERY);
    this.media.addEventListener('change', (event) => {
      if (this.snapshot.preference !== 'system') return;
      this.commit({ preference: 'system', resolved: event.matches ? 'light' : 'dark' });
    });
  }

  private commit(next: ThemeSnapshot): void {
    if (next.preference === this.snapshot.preference && next.resolved === this.snapshot.resolved) {
      return;
    }
    this.snapshot = next;
    if (typeof document !== 'undefined') {
      document.documentElement.dataset.theme = next.resolved;
    }
    for (const listener of this.listeners) listener();
  }

  /** Test seam: resets in-memory state without touching storage. */
  reset(): void {
    this.hydrated = false;
    this.media = null;
    this.snapshot = { preference: DEFAULT_THEME_PREFERENCE, resolved: SERVER_THEME };
  }
}

export const themeStore = new ThemeStore();
