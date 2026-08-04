'use client';

import { useTheme } from '@/hooks/useTheme';
import { themeLabel, type ThemePreference } from '@/lib/theme';

/** Glyphs, not words, so the control stays the same width in a dense header. */
const glyph: Record<ThemePreference, string> = {
  system: '◐',
  light: '☀',
  dark: '☾',
};

/**
 * Cycles system → light → dark.
 *
 * A three-state control rather than a binary switch: "follow the OS" is a real preference,
 * and collapsing it into light/dark means a user who never touched the control is silently
 * pinned to whichever theme they happened to load first.
 */
export function ThemeToggle() {
  const { preference, cycle } = useTheme();

  return (
    <button
      type="button"
      onClick={cycle}
      // The server cannot know the stored preference, so the first client render legitimately
      // disagrees with the SSR markup on the glyph and the label.
      suppressHydrationWarning
      title={`Theme: ${themeLabel[preference]} (click to change)`}
      aria-label={`Theme: ${themeLabel[preference]}. Click to change.`}
      className="rounded border border-[var(--color-border-subtle)] px-2 py-1 text-[11px] text-[var(--color-text-muted)] hover:bg-[var(--color-surface-hover)] hover:text-[var(--color-text-primary)]"
    >
      <span suppressHydrationWarning>{glyph[preference]}</span>
    </button>
  );
}
