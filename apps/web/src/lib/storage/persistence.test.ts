import { describe, expect, it } from 'vitest';
import {
  defaultState,
  loadState,
  migrateV1ToV2,
  parseImport,
  parsePersisted,
  parseSettings,
  saveState,
  serializeExport,
  type StorageLike,
} from './persistence';
import {
  DEFAULT_SETTINGS,
  STORAGE_KEY,
  STORAGE_KEY_V1,
  STORAGE_VERSION,
  WATCHLIST_MAX_SYMBOLS,
} from '@/lib/constants';

/** In-memory storage with an optional write failure, standing in for localStorage. */
function memoryStorage(
  initial?: string,
  failWrite?: Error,
  legacy?: string,
): StorageLike & { value: string | null; legacy: string | null } {
  return {
    value: initial ?? null,
    legacy: legacy ?? null,
    getItem(key) {
      if (key === STORAGE_KEY) return this.value;
      if (key === STORAGE_KEY_V1) return this.legacy;
      return null;
    },
    setItem(key, value) {
      if (failWrite) throw failWrite;
      if (key === STORAGE_KEY) this.value = value;
    },
    removeItem(key) {
      if (key === STORAGE_KEY) this.value = null;
    },
  };
}

/** A payload in the shape the previous release wrote. */
function v1Payload(overrides: Record<string, unknown> = {}) {
  return {
    version: 1,
    symbols: ['BTCUSDT', 'ETHUSDT'],
    settings: {
      emaFastPeriod: 34,
      emaSlowPeriod: 89,
      formationWindow: 7,
      touchThreshold: 0.003,
      enabledTimeframes: ['1h', '4h'],
      minQuoteVolume24h: 250_000,
      alertsWatchlistOnly: true,
      alertCooldownMs: 90_000,
      muted: true,
      notificationsEnabled: true,
    },
    ...overrides,
  };
}

describe('parseSettings', () => {
  it('falls back to defaults for a non-object', () => {
    expect(parseSettings(null)).toEqual(DEFAULT_SETTINGS);
    expect(parseSettings('nope')).toEqual(DEFAULT_SETTINGS);
  });

  it('keeps valid values and replaces invalid ones', () => {
    const settings = parseSettings({
      emaPeriods: [5, 20, 60, 120, 240],
      formationWindow: -5,
      touchThreshold: 0.002,
      muted: 'yes',
      enabledTimeframes: ['1h', 'bogus', '4h'],
    });

    expect(settings.emaPeriods).toEqual([5, 20, 60, 120, 240]);
    expect(settings.formationWindow).toBe(DEFAULT_SETTINGS.formationWindow);
    expect(settings.touchThreshold).toBe(0.002);
    expect(settings.muted).toBe(DEFAULT_SETTINGS.muted);
    expect(settings.enabledTimeframes).toEqual(['1h', '4h']);
  });

  it('refuses a period set wholesale rather than repairing it', () => {
    // A partly coerced ribbon would classify against periods the user never chose.
    expect(parseSettings({ emaPeriods: [25, 7, 50] }).emaPeriods).toEqual(
      DEFAULT_SETTINGS.emaPeriods,
    );
    expect(parseSettings({ emaPeriods: [7] }).emaPeriods).toEqual(DEFAULT_SETTINGS.emaPeriods);
    expect(parseSettings({ emaPeriods: ['7', '25'] }).emaPeriods).toEqual(
      DEFAULT_SETTINGS.emaPeriods,
    );
  });

  it('clamps the confirmation threshold to the enabled timeframe count', () => {
    const settings = parseSettings({ enabledTimeframes: ['1h', '4h'], minAlignedTimeframes: 5 });
    expect(settings.minAlignedTimeframes).toBe(2);
  });

  it('falls back to the default anchor for an unknown timeframe', () => {
    expect(parseSettings({ anchorTimeframe: '3h' }).anchorTimeframe).toBe(
      DEFAULT_SETTINGS.anchorTimeframe,
    );
    expect(parseSettings({ anchorTimeframe: '4h' }).anchorTimeframe).toBe('4h');
  });

  it('restores the default timeframe sets when none survive validation', () => {
    expect(parseSettings({ enabledTimeframes: ['bogus'] }).enabledTimeframes).toEqual(
      DEFAULT_SETTINGS.enabledTimeframes,
    );
    expect(parseSettings({ crossAlertTimeframes: ['bogus'] }).crossAlertTimeframes).toEqual(
      DEFAULT_SETTINGS.crossAlertTimeframes,
    );
  });
});

describe('migrateV1ToV2', () => {
  it('keeps everything the user curated', () => {
    const migrated = migrateV1ToV2(v1Payload())!;

    expect(migrated.version).toBe(STORAGE_VERSION);
    expect(migrated.symbols).toEqual(['BTCUSDT', 'ETHUSDT']);
    expect(migrated.settings.enabledTimeframes).toEqual(['1h', '4h']);
    expect(migrated.settings.formationWindow).toBe(7);
    expect(migrated.settings.touchThreshold).toBe(0.003);
    expect(migrated.settings.minQuoteVolume24h).toBe(250_000);
    expect(migrated.settings.alertCooldownMs).toBe(90_000);
    expect(migrated.settings.muted).toBe(true);
    expect(migrated.settings.alertsWatchlistOnly).toBe(true);
  });

  it('drops the old fast/slow pair for the new ribbon defaults', () => {
    // A two-line ribbon cannot express the alignment the new classifier reads, so
    // carrying 34/89 forward would silently keep the noisy behaviour.
    const migrated = migrateV1ToV2(v1Payload())!;

    expect(migrated.settings.emaPeriods).toEqual(DEFAULT_SETTINGS.emaPeriods);
    expect(migrated.settings).not.toHaveProperty('emaFastPeriod');
    expect(migrated.settings).not.toHaveProperty('emaSlowPeriod');
  });

  it('applies defaults for the fields v1 never had', () => {
    const migrated = migrateV1ToV2(v1Payload())!;

    expect(migrated.settings.minAlignedTimeframes).toBe(DEFAULT_SETTINGS.minAlignedTimeframes);
    expect(migrated.settings.anchorTimeframe).toBe(DEFAULT_SETTINGS.anchorTimeframe);
    expect(migrated.settings.crossAlertTimeframes).toEqual(DEFAULT_SETTINGS.crossAlertTimeframes);
  });

  it('refuses anything that is not a v1 payload', () => {
    expect(migrateV1ToV2(null)).toBeNull();
    expect(migrateV1ToV2({ version: 2, symbols: [] })).toBeNull();
    expect(migrateV1ToV2('nope')).toBeNull();
  });
});

describe('parsePersisted', () => {
  it('accepts a well-formed payload', () => {
    const outcome = parsePersisted({
      version: STORAGE_VERSION,
      symbols: ['btcusdt', 'ETHUSDT', 'btcusdt'],
      settings: { emaPeriods: [5, 20, 60, 120, 240] },
    });

    expect(outcome.status).toBe('ok');
    expect(outcome.state.symbols).toEqual(['BTCUSDT', 'ETHUSDT']);
    expect(outcome.state.settings.emaPeriods).toEqual([5, 20, 60, 120, 240]);
  });

  it('refuses an unrecognised version rather than coercing it', () => {
    const outcome = parsePersisted({ version: 99, symbols: ['BTCUSDT'] });

    expect(outcome.status).toBe('unsupported-version');
    expect(outcome.state).toEqual(defaultState());
    expect(outcome.status === 'unsupported-version' && outcome.message).toMatch(/version 99/);
  });

  it('treats a non-object payload as corrupt', () => {
    expect(parsePersisted(['a', 'b']).status).toBe('corrupt');
    expect(parsePersisted(null).status).toBe('corrupt');
  });

  it('drops non-string symbol entries', () => {
    const outcome = parsePersisted({ version: STORAGE_VERSION, symbols: ['BTCUSDT', 42, null] });
    expect(outcome.state.symbols).toEqual(['BTCUSDT']);
  });
});

describe('loadState', () => {
  it('returns defaults when nothing is stored', () => {
    const outcome = loadState(memoryStorage());
    expect(outcome.status).toBe('empty');
    expect(outcome.state).toEqual(defaultState());
  });

  it('resets safely on unparseable data', () => {
    const outcome = loadState(memoryStorage('{not json'));
    expect(outcome.status).toBe('corrupt');
    expect(outcome.state).toEqual(defaultState());
  });

  it('reports unavailable storage without throwing', () => {
    const outcome = loadState(null);
    expect(outcome.status).toBe('corrupt');
    expect(outcome.state).toEqual(defaultState());
  });

  it('upgrades a v1 payload and persists the result', () => {
    const storage = memoryStorage(undefined, undefined, JSON.stringify(v1Payload()));
    const outcome = loadState(storage);

    expect(outcome.status).toBe('migrated');
    expect(outcome.state.symbols).toEqual(['BTCUSDT', 'ETHUSDT']);
    expect(outcome.state.settings.emaPeriods).toEqual(DEFAULT_SETTINGS.emaPeriods);
    expect(JSON.parse(storage.value!).version).toBe(STORAGE_VERSION);
  });

  it('never touches the v1 value while upgrading', () => {
    // Leaving it in place means a failed migration costs the user nothing.
    const legacy = JSON.stringify(v1Payload());
    const storage = memoryStorage(undefined, undefined, legacy);
    loadState(storage);

    expect(storage.legacy).toBe(legacy);
  });

  it('prefers an existing v2 payload over the v1 one', () => {
    const storage = memoryStorage(
      JSON.stringify({ ...defaultState(), symbols: ['SOLUSDT'] }),
      undefined,
      JSON.stringify(v1Payload()),
    );

    expect(loadState(storage).state.symbols).toEqual(['SOLUSDT']);
  });

  it('falls back to defaults when the v1 payload cannot be upgraded', () => {
    const storage = memoryStorage(undefined, undefined, '{not json');
    const outcome = loadState(storage);

    expect(outcome.status).toBe('corrupt');
    expect(outcome.state).toEqual(defaultState());
    expect(storage.value).toBeNull();
  });

  it('round-trips a saved state', () => {
    const storage = memoryStorage();
    const state = { ...defaultState(), symbols: ['BTCUSDT'] };

    expect(saveState(state, storage)).toEqual({ ok: true });
    expect(loadState(storage).state.symbols).toEqual(['BTCUSDT']);
  });
});

describe('saveState', () => {
  it('reports a quota failure without throwing', () => {
    const quota = new DOMException('full', 'QuotaExceededError');
    const outcome = saveState(defaultState(), memoryStorage(undefined, quota));

    expect(outcome.ok).toBe(false);
    expect(outcome.ok === false && outcome.message).toMatch(/full/);
  });

  it('reports a generic write failure without throwing', () => {
    const outcome = saveState(defaultState(), memoryStorage(undefined, new Error('denied')));

    expect(outcome.ok).toBe(false);
    expect(outcome.ok === false && outcome.message).toMatch(/session only/);
  });

  it('reports unavailable storage', () => {
    expect(saveState(defaultState(), null).ok).toBe(false);
  });
});

describe('import and export', () => {
  it('round-trips through export and import', () => {
    const state = { ...defaultState(), symbols: ['BTCUSDT', 'ETHUSDT'] };
    const outcome = parseImport(serializeExport(state));

    expect(outcome.ok).toBe(true);
    expect(outcome.ok && outcome.state.symbols).toEqual(['BTCUSDT', 'ETHUSDT']);
  });

  it('rejects non-JSON input', () => {
    const outcome = parseImport('nope');
    expect(outcome.ok).toBe(false);
    expect(outcome.ok === false && outcome.message).toMatch(/valid JSON/);
  });

  it('rejects a payload that is not a watchlist export', () => {
    const outcome = parseImport('{"hello":"world"}');
    expect(outcome.ok).toBe(false);
  });

  it('rejects an unsupported version with an explanatory message', () => {
    const outcome = parseImport(JSON.stringify({ version: 42, symbols: [] }));
    expect(outcome.ok).toBe(false);
    expect(outcome.ok === false && outcome.message).toMatch(/version 42/);
  });

  // Refused rather than truncated. Importing the first fifty of a larger file would look
  // like it worked and leave the user to find the missing pairs later, and the server
  // enforces the same cap and would reject the upload anyway.
  it('rejects an import that exceeds the watchlist cap', () => {
    const symbols = Array.from(
      { length: WATCHLIST_MAX_SYMBOLS + 1 },
      (_, i) => `SYM${i}USDT`,
    );
    const outcome = parseImport(JSON.stringify({ ...defaultState(), symbols }));

    expect(outcome.ok).toBe(false);
    expect(outcome.ok === false && outcome.message).toMatch(
      new RegExp(`${WATCHLIST_MAX_SYMBOLS + 1} pairs`),
    );
  });

  it('accepts an import exactly at the cap', () => {
    const symbols = Array.from({ length: WATCHLIST_MAX_SYMBOLS }, (_, i) => `SYM${i}USDT`);
    const outcome = parseImport(JSON.stringify({ ...defaultState(), symbols }));

    expect(outcome.ok).toBe(true);
    expect(outcome.ok && outcome.state.symbols).toHaveLength(WATCHLIST_MAX_SYMBOLS);
  });
});
