'use client';

// React 19's `set-state-in-effect` rule flags `setClient(...)` here.
// The hook intentionally rebuilds the client only when `isSignedIn`
// flips (guarded by `lastSignedIn.current`), so the setState is not
// actually cascading. The guard is opaque to the rule's static
// analysis, so we silence the rule for this file. See the long
// comment in src/app/settings/telegram/page.tsx for the broader
// context.
/* eslint-disable react-hooks/set-state-in-effect */

import { useAuth } from '@clerk/nextjs';
import { useEffect, useRef, useState } from 'react';
import { TelegramClient } from '@/lib/api/telegramClient';

/**
 * An API client bound to the signed-in session, or null when signed out.
 *
 * Mirrors useAccountClient so a settings page can call into the
 * /v1/telegram/* endpoints with the same `getToken` injection pattern
 * the rest of the web app uses.
 *
 * Implementation note: Clerk's `getToken` is a fresh function on every
 * render, so it can't be a memo dep. We stash the latest `getToken` in
 * a ref via an effect (no ref writes during render — the React 19
 * refs rule). The client is built once, when sign-in flips, and holds
 * a closure over that ref so it always calls the current `getToken`
 * without re-rendering the component.
 */
export function useTelegramClient(): TelegramClient | null {
  const { isSignedIn, getToken } = useAuth();
  const getTokenRef = useRef(getToken);
  const [client, setClient] = useState<TelegramClient | null>(null);
  const lastSignedIn = useRef<boolean | undefined>(undefined);

  useEffect(() => {
    getTokenRef.current = getToken;
  });

  useEffect(() => {
    if (lastSignedIn.current === isSignedIn) return;
    lastSignedIn.current = isSignedIn;
    if (!isSignedIn) {
      setClient(null);
      return;
    }
    setClient(new TelegramClient({ getToken: () => getTokenRef.current() }));
  }, [isSignedIn]);

  return client;
}
