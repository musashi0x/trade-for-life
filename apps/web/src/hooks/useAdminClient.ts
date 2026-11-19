'use client';

// Same shape as useTelegramClient: the client is rebuilt only when sign-in flips, which the
// set-state-in-effect rule cannot see through. See src/app/settings/telegram/page.tsx.
/* eslint-disable react-hooks/set-state-in-effect */

import { useAuth } from '@clerk/nextjs';
import { useEffect, useRef, useState } from 'react';
import { AdminClient } from '@/lib/api/adminClient';
import type { TokenSource } from '@/lib/api/marketData';

/** An admin API client bound to the signed-in session, or null when signed out. */
export function useAdminClient(): AdminClient | null {
  const getToken = useTokenSource();
  const { isSignedIn } = useAuth();
  const [client, setClient] = useState<AdminClient | null>(null);
  const lastSignedIn = useRef<boolean | undefined>(undefined);

  useEffect(() => {
    if (lastSignedIn.current === isSignedIn) return;
    lastSignedIn.current = isSignedIn;
    setClient(isSignedIn ? new AdminClient({ getToken }) : null);
  }, [isSignedIn, getToken]);

  return client;
}

/**
 * Whether the signed-in user is an admin: null while unknown, then the API's answer. The API
 * is the only authorization; this only decides whether to show the link.
 */
export function useIsAdmin(): boolean | null {
  const client = useAdminClient();
  const [isAdmin, setIsAdmin] = useState<boolean | null>(null);

  useEffect(() => {
    if (!client) {
      setIsAdmin(null);
      return;
    }
    let live = true;
    client
      .isAdmin()
      .then((v) => live && setIsAdmin(v))
      .catch(() => live && setIsAdmin(false));
    return () => {
      live = false;
    };
  }, [client]);

  return isAdmin;
}

/** A stable token source that always calls Clerk's current getToken. */
export function useTokenSource(): TokenSource {
  const { getToken } = useAuth();
  const ref = useRef(getToken);
  useEffect(() => {
    ref.current = getToken;
  });
  const [source] = useState<TokenSource>(() => () => ref.current());
  return source;
}
