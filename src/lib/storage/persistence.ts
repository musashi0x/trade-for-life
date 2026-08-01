import type { PersistedState, ScannerSettings, Timeframe } from '@/types';
import {
  DEFAULT_SETTINGS,
  STORAGE_KEY,
  STORAGE_VERSION,
  WATCHLIST_MAX_SYMBOLS,
} from '@/lib/constants';
import { isTimeframe } from '@/lib/timeframes';

export type LoadOutcome =
  | { status: 'ok'; state: PersistedState }
  | { status: 'empty'; state: PersistedState }
  | { status: 'corrupt'; state: PersistedState; message: string }
  | { status: 'unsupported-version'; state: PersistedState; message: string };

export function defaultState(): PersistedState {
  return { version: STORAGE_VERSION, symbols: [], settings: { ...DEFAULT_SETTINGS } };
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

/**
 * Coerces a stored settings object, filling any missing or invalid field from the
 * defaults. Being permissive here means a settings key added in a later release does
 * not invalidate a user's whole saved watchlist.
 */
export function parseSettings(raw: unknown): ScannerSettings {
  if (!isRecord(raw)) return { ...DEFAULT_SETTINGS };

  const num = (key: keyof ScannerSettings, min: number, max: number): number => {
    const value = raw[key];
    return typeof value === 'number' && Number.isFinite(value) && value >= min && value <= max
      ? value
      : (DEFAULT_SETTINGS[key] as number);
  };

  const bool = (key: keyof ScannerSettings): boolean =>
    typeof raw[key] === 'boolean' ? (raw[key] as boolean) : (DEFAULT_SETTINGS[key] as boolean);

  const timeframes = Array.isArray(raw.enabledTimeframes)
    ? (raw.enabledTimeframes.filter(isTimeframe) as Timeframe[])
    : [];

  return {
    emaFastPeriod: num('emaFastPeriod', 2, 400),
    emaSlowPeriod: num('emaSlowPeriod', 3, 400),
    formationWindow: num('formationWindow', 1, 100),
    touchThreshold: num('touchThreshold', 0, 1),
    enabledTimeframes:
      timeframes.length > 0 ? timeframes : [...DEFAULT_SETTINGS.enabledTimeframes],
    minQuoteVolume24h: num('minQuoteVolume24h', 0, Number.MAX_SAFE_INTEGER),
    alertsWatchlistOnly: bool('alertsWatchlistOnly'),
    alertCooldownMs: num('alertCooldownMs', 0, 3_600_000),
    muted: bool('muted'),
    notificationsEnabled: bool('notificationsEnabled'),
  };
}

export function normalizeSymbols(raw: unknown): string[] {
  if (!Array.isArray(raw)) return [];
  const seen = new Set<string>();
  for (const entry of raw) {
    if (typeof entry !== 'string') continue;
    const symbol = entry.trim().toUpperCase();
    if (symbol.length > 0) seen.add(symbol);
    if (seen.size >= WATCHLIST_MAX_SYMBOLS) break;
  }
  return [...seen];
}

/**
 * Validates a persisted payload.
 *
 * An unrecognised `version` is refused outright rather than coerced: a future schema
 * could mean something different by the same field names, and silently reinterpreting
 * it would corrupt the user's watchlist.
 */
export function parsePersisted(raw: unknown): LoadOutcome {
  if (!isRecord(raw)) {
    return { status: 'corrupt', state: defaultState(), message: 'Saved data was not an object.' };
  }

  if (raw.version !== STORAGE_VERSION) {
    return {
      status: 'unsupported-version',
      state: defaultState(),
      message: `Saved watchlist uses format version ${String(raw.version)}, which this version cannot read. Starting fresh.`,
    };
  }

  return {
    status: 'ok',
    state: {
      version: STORAGE_VERSION,
      symbols: normalizeSymbols(raw.symbols),
      settings: parseSettings(raw.settings),
    },
  };
}

export interface StorageLike {
  getItem(key: string): string | null;
  setItem(key: string, value: string): void;
  removeItem(key: string): void;
}

function browserStorage(): StorageLike | null {
  try {
    if (typeof window === 'undefined' || !window.localStorage) return null;
    return window.localStorage;
  } catch {
    // Storage can throw outright when blocked by browser privacy settings.
    return null;
  }
}

export function loadState(storage: StorageLike | null = browserStorage()): LoadOutcome {
  if (!storage) {
    return {
      status: 'corrupt',
      state: defaultState(),
      message: 'Browser storage is unavailable; the watchlist will not persist.',
    };
  }

  let serialized: string | null;
  try {
    serialized = storage.getItem(STORAGE_KEY);
  } catch {
    return {
      status: 'corrupt',
      state: defaultState(),
      message: 'Browser storage could not be read; the watchlist will not persist.',
    };
  }

  if (serialized === null) return { status: 'empty', state: defaultState() };

  try {
    return parsePersisted(JSON.parse(serialized));
  } catch {
    return {
      status: 'corrupt',
      state: defaultState(),
      message: 'Saved watchlist could not be parsed and has been reset.',
    };
  }
}

export type SaveOutcome = { ok: true } | { ok: false; message: string };

export function saveState(
  state: PersistedState,
  storage: StorageLike | null = browserStorage(),
): SaveOutcome {
  if (!storage) {
    return { ok: false, message: 'Browser storage is unavailable; changes will not persist.' };
  }

  try {
    storage.setItem(STORAGE_KEY, JSON.stringify(state));
    return { ok: true };
  } catch (error) {
    const quota =
      error instanceof DOMException &&
      (error.name === 'QuotaExceededError' || error.name === 'NS_ERROR_DOM_QUOTA_REACHED');
    return {
      ok: false,
      message: quota
        ? 'Browser storage is full; the watchlist is kept for this session only.'
        : 'Browser storage rejected the write; the watchlist is kept for this session only.',
    };
  }
}

export type ImportOutcome =
  | { ok: true; state: PersistedState }
  | { ok: false; message: string };

/** Validates an imported file, leaving current state untouched when it does not parse. */
export function parseImport(json: string): ImportOutcome {
  let raw: unknown;
  try {
    raw = JSON.parse(json);
  } catch {
    return { ok: false, message: 'That file is not valid JSON.' };
  }

  const outcome = parsePersisted(raw);
  if (outcome.status === 'ok') return { ok: true, state: outcome.state };

  return {
    ok: false,
    message:
      outcome.status === 'unsupported-version'
        ? outcome.message
        : 'That file does not look like a watchlist export.',
  };
}

export function serializeExport(state: PersistedState): string {
  return JSON.stringify(state, null, 2);
}
