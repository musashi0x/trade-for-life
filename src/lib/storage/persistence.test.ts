import { describe, expect, it } from 'vitest';
import {
  defaultState,
  loadState,
  parseImport,
  parsePersisted,
  parseSettings,
  saveState,
  serializeExport,
  type StorageLike,
} from './persistence';
import { DEFAULT_SETTINGS, STORAGE_KEY, STORAGE_VERSION } from '@/lib/constants';

/** In-memory storage with an optional write failure, standing in for localStorage. */
function memoryStorage(initial?: string, failWrite?: Error): StorageLike & { value: string | null } {
  return {
    value: initial ?? null,
    getItem(key) {
      return key === STORAGE_KEY ? this.value : null;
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

describe('parseSettings', () => {
  it('falls back to defaults for a non-object', () => {
    expect(parseSettings(null)).toEqual(DEFAULT_SETTINGS);
    expect(parseSettings('nope')).toEqual(DEFAULT_SETTINGS);
  });

  it('keeps valid values and replaces invalid ones', () => {
    const settings = parseSettings({
      emaFastPeriod: 20,
      emaSlowPeriod: -5,
      touchThreshold: 0.002,
      muted: 'yes',
      enabledTimeframes: ['1h', 'bogus', '4h'],
    });

    expect(settings.emaFastPeriod).toBe(20);
    expect(settings.emaSlowPeriod).toBe(DEFAULT_SETTINGS.emaSlowPeriod);
    expect(settings.touchThreshold).toBe(0.002);
    expect(settings.muted).toBe(DEFAULT_SETTINGS.muted);
    expect(settings.enabledTimeframes).toEqual(['1h', '4h']);
  });

  it('restores the default timeframe set when none survive validation', () => {
    expect(parseSettings({ enabledTimeframes: ['bogus'] }).enabledTimeframes).toEqual(
      DEFAULT_SETTINGS.enabledTimeframes,
    );
  });
});

describe('parsePersisted', () => {
  it('accepts a well-formed payload', () => {
    const outcome = parsePersisted({
      version: STORAGE_VERSION,
      symbols: ['btcusdt', 'ETHUSDT', 'btcusdt'],
      settings: { emaFastPeriod: 21 },
    });

    expect(outcome.status).toBe('ok');
    expect(outcome.state.symbols).toEqual(['BTCUSDT', 'ETHUSDT']);
    expect(outcome.state.settings.emaFastPeriod).toBe(21);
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
});
