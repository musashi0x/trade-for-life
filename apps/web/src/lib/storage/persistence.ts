import type { PersistedState, ScannerSettings, Timeframe } from '@/types';
import {
  DEFAULT_SETTINGS,
  STORAGE_KEY,
  STORAGE_KEY_V1,
  STORAGE_VERSION,
  STORAGE_VERSION_V1,
  WATCHLIST_MAX_SYMBOLS,
} from '@/lib/constants';
import { isTimeframe } from '@/lib/timeframes';
import { validateEmaPeriods } from '@/lib/indicators/trend';
import { clampMinAlignedTimeframes } from '@/lib/indicators/mtf';

export type LoadOutcome =
  | { status: 'ok'; state: PersistedState }
  | { status: 'migrated'; state: PersistedState }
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

  const timeframeList = (key: 'enabledTimeframes' | 'crossAlertTimeframes'): Timeframe[] => {
    const value = raw[key];
    const parsed = Array.isArray(value) ? (value.filter(isTimeframe) as Timeframe[]) : [];
    return parsed.length > 0 ? parsed : [...DEFAULT_SETTINGS[key]];
  };

  const enabledTimeframes = timeframeList('enabledTimeframes');

  // A period set that fails validation is refused wholesale rather than repaired: a
  // partially coerced ribbon would silently classify against periods the user never chose.
  const periods = Array.isArray(raw.emaPeriods) ? (raw.emaPeriods as unknown[]) : null;
  const emaPeriods =
    periods !== null &&
    periods.every((p): p is number => typeof p === 'number') &&
    validateEmaPeriods(periods).ok
      ? periods
      : [...DEFAULT_SETTINGS.emaPeriods];

  const anchorTimeframe = isTimeframe(raw.anchorTimeframe)
    ? raw.anchorTimeframe
    : DEFAULT_SETTINGS.anchorTimeframe;

  return {
    emaPeriods,
    formationWindow: num('formationWindow', 1, 100),
    touchThreshold: num('touchThreshold', 0, 1),
    enabledTimeframes,
    minAlignedTimeframes: clampMinAlignedTimeframes(
      num('minAlignedTimeframes', 1, 100),
      enabledTimeframes.length,
    ),
    anchorTimeframe,
    crossAlertTimeframes: timeframeList('crossAlertTimeframes'),
    minQuoteVolume24h: num('minQuoteVolume24h', 0, Number.MAX_SAFE_INTEGER),
    alertsWatchlistOnly: bool('alertsWatchlistOnly'),
    alertCooldownMs: num('alertCooldownMs', 0, 3_600_000),
    muted: bool('muted'),
    notificationsEnabled: bool('notificationsEnabled'),
  };
}

/**
 * Every distinct symbol in a payload, uppercased, with no cap applied.
 *
 * Kept separate from `normalizeSymbols` so an importer can tell "this file is too big" from
 * "here are the first fifty of them" — which is the difference between refusing a file and
 * silently discarding part of it.
 */
export function allSymbols(raw: unknown): string[] {
  if (!Array.isArray(raw)) return [];
  const seen = new Set<string>();
  for (const entry of raw) {
    if (typeof entry !== 'string') continue;
    const symbol = entry.trim().toUpperCase();
    if (symbol.length > 0) seen.add(symbol);
  }
  return [...seen];
}

export function normalizeSymbols(raw: unknown): string[] {
  return allSymbols(raw).slice(0, WATCHLIST_MAX_SYMBOLS);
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

/**
 * Upgrades a version 1 payload to version 2.
 *
 * The old `emaFastPeriod`/`emaSlowPeriod` pair is dropped rather than mapped into the new
 * period array: a two-line ribbon cannot express the alignment the new classifier reads,
 * so carrying it forward would silently keep the user on the noisy behaviour this release
 * replaces. Everything the user actually curated — symbols, enabled timeframes, volume
 * floor, cooldown, mute — is preserved. Returns `null` when the payload is not a
 * recognisable v1 state, so the caller can fall back rather than persist garbage.
 */
export function migrateV1ToV2(raw: unknown): PersistedState | null {
  if (!isRecord(raw) || raw.version !== STORAGE_VERSION_V1) return null;

  return {
    version: STORAGE_VERSION,
    symbols: normalizeSymbols(raw.symbols),
    // `parseSettings` ignores keys it does not know and defaults the ones it cannot find,
    // which is exactly the v1 -> v2 field mapping.
    settings: parseSettings(raw.settings),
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

  if (serialized === null) return loadLegacy(storage);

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

/**
 * Reads and upgrades a v1 payload when no v2 one exists.
 *
 * The v1 value is never removed. It lives under its own key, and leaving it in place
 * means a failed or half-written migration costs the user nothing — the worst case is
 * that they start from defaults with their old watchlist still recoverable.
 */
function loadLegacy(storage: StorageLike): LoadOutcome {
  let serialized: string | null;
  try {
    serialized = storage.getItem(STORAGE_KEY_V1);
  } catch {
    return { status: 'empty', state: defaultState() };
  }

  if (serialized === null) return { status: 'empty', state: defaultState() };

  let migrated: PersistedState | null = null;
  try {
    migrated = migrateV1ToV2(JSON.parse(serialized));
  } catch {
    migrated = null;
  }

  if (migrated === null || parsePersisted(migrated).status !== 'ok') {
    return {
      status: 'corrupt',
      state: defaultState(),
      message: 'The saved watchlist from the previous version could not be upgraded.',
    };
  }

  // Write only after the upgraded payload has validated.
  saveState(migrated, storage);
  return { status: 'migrated', state: migrated };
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

  // Refused rather than truncated. Silently importing the first fifty of a larger file
  // would look like it worked and leave the user to discover the missing pairs later; the
  // server enforces the same cap and would reject the upload anyway.
  const symbolCount = isRecord(raw) ? allSymbols(raw.symbols).length : 0;
  if (symbolCount > WATCHLIST_MAX_SYMBOLS) {
    return {
      ok: false,
      message: `That file holds ${symbolCount} pairs; a watchlist takes at most ${WATCHLIST_MAX_SYMBOLS}.`,
    };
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
