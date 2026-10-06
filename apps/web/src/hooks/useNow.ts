'use client';

import { useEffect, useState } from 'react';

/**
 * The current time, ticking every `intervalMs` while `active` and frozen otherwise, for
 * "updated 12s ago" labels. Inactive by default so a live feed costs no timer.
 */
export function useNow(active: boolean, intervalMs = 1000): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    if (!active) return;
    const tick = () => setNow(Date.now());
    const id = setInterval(tick, intervalMs);
    // An immediate tick too, so the first label after activation is not up to a second old.
    const first = setTimeout(tick, 0);
    return () => {
      clearInterval(id);
      clearTimeout(first);
    };
  }, [active, intervalMs]);
  return now;
}

/** `12s`, `4m`, `3h` — the age of a timestamp, coarse on purpose. */
export function formatAge(ms: number): string {
  const s = Math.max(0, Math.round(ms / 1000));
  if (s < 60) return `${s}s`;
  const m = Math.round(s / 60);
  if (m < 60) return `${m}m`;
  return `${Math.round(m / 60)}h`;
}
