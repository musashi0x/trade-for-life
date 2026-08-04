import { describe, expect, it } from 'vitest';
import {
  DEFAULT_THEME_PREFERENCE,
  LIGHT_MEDIA_QUERY,
  THEME_BOOTSTRAP_SCRIPT,
  THEME_CYCLE,
  THEME_STORAGE_KEY,
  nextThemePreference,
  parseThemePreference,
  resolveTheme,
  type ThemePreference,
} from './theme';

describe('parseThemePreference', () => {
  it('accepts the three known preferences', () => {
    expect(parseThemePreference('system')).toBe('system');
    expect(parseThemePreference('light')).toBe('light');
    expect(parseThemePreference('dark')).toBe('dark');
  });

  it('falls back for anything else, including values from an older build', () => {
    for (const raw of [null, undefined, '', 'Dark', 'auto', 0, {}]) {
      expect(parseThemePreference(raw)).toBe(DEFAULT_THEME_PREFERENCE);
    }
  });
});

describe('resolveTheme', () => {
  it('follows the OS only when the preference is system', () => {
    expect(resolveTheme('system', true)).toBe('light');
    expect(resolveTheme('system', false)).toBe('dark');
  });

  it('ignores the OS once a theme is chosen explicitly', () => {
    expect(resolveTheme('light', false)).toBe('light');
    expect(resolveTheme('dark', true)).toBe('dark');
  });
});

describe('nextThemePreference', () => {
  it('cycles through every preference and returns to the start', () => {
    let preference = DEFAULT_THEME_PREFERENCE;
    const seen: ThemePreference[] = [preference];
    for (let i = 0; i < THEME_CYCLE.length; i += 1) {
      preference = nextThemePreference(preference);
      seen.push(preference);
    }
    expect(seen).toEqual([...THEME_CYCLE, THEME_CYCLE[0]]);
  });
});

describe('THEME_BOOTSTRAP_SCRIPT', () => {
  // The script cannot import resolveTheme, so it restates the rule. These assertions are
  // what keeps the duplicate in step with the module.
  it('reads the same storage key and media query the store uses', () => {
    expect(THEME_BOOTSTRAP_SCRIPT).toContain(THEME_STORAGE_KEY);
    expect(THEME_BOOTSTRAP_SCRIPT).toContain(LIGHT_MEDIA_QUERY);
  });

  it('resolves the same way the store does', () => {
    const run = (stored: string | null, prefersLight: boolean): string | undefined => {
      const dataset: { theme?: string } = {};
      const scope = {
        localStorage: { getItem: () => stored },
        window: { matchMedia: () => ({ matches: prefersLight }) },
        document: { documentElement: { dataset } },
      };
      new Function(
        'localStorage',
        'window',
        'document',
        THEME_BOOTSTRAP_SCRIPT,
      )(scope.localStorage, scope.window, scope.document);
      return dataset.theme;
    };

    expect(run('light', false)).toBe(resolveTheme('light', false));
    expect(run('dark', true)).toBe(resolveTheme('dark', true));
    expect(run('system', true)).toBe(resolveTheme('system', true));
    expect(run(null, true)).toBe(resolveTheme(DEFAULT_THEME_PREFERENCE, true));
    expect(run(null, false)).toBe(resolveTheme(DEFAULT_THEME_PREFERENCE, false));
  });

  it('never throws when storage access is blocked', () => {
    const dataset: { theme?: string } = {};
    const throwingStorage = {
      getItem: () => {
        throw new Error('storage disabled');
      },
    };
    expect(() =>
      new Function(
        'localStorage',
        'window',
        'document',
        THEME_BOOTSTRAP_SCRIPT,
      )(throwingStorage, { matchMedia: () => ({ matches: false }) }, {
        documentElement: { dataset },
      }),
    ).not.toThrow();
  });
});
