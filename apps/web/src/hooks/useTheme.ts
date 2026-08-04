'use client';

import { useCallback, useSyncExternalStore } from 'react';
import {
  nextThemePreference,
  themeStore,
  type ResolvedTheme,
  type ThemePreference,
} from '@/lib/theme';

export interface ThemeControls {
  preference: ThemePreference;
  resolved: ResolvedTheme;
  setPreference: (preference: ThemePreference) => void;
  /** Advances system → light → dark → system. */
  cycle: () => void;
}

export function useTheme(): ThemeControls {
  const snapshot = useSyncExternalStore(
    themeStore.subscribe,
    themeStore.getSnapshot,
    themeStore.getServerSnapshot,
  );

  const setPreference = useCallback((preference: ThemePreference) => {
    themeStore.setPreference(preference);
  }, []);

  const cycle = useCallback(() => {
    themeStore.setPreference(nextThemePreference(themeStore.getSnapshot().preference));
  }, []);

  return { preference: snapshot.preference, resolved: snapshot.resolved, setPreference, cycle };
}
