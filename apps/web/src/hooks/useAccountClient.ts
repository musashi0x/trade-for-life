'use client';

import { useAuth } from '@clerk/nextjs';
import { useMemo } from 'react';
import { AccountClient } from '@/lib/api/accountClient';

/**
 * An API client bound to the signed-in session, or null when signed out.
 *
 * Null rather than a client that throws: "signed out" is a supported mode of this app, not
 * an error, and callers branch on it to fall back to local storage.
 */
export function useAccountClient(): AccountClient | null {
  const { isSignedIn, getToken } = useAuth();

  return useMemo(() => {
    if (!isSignedIn) return null;
    // getToken is stable across renders for a given session; the client is rebuilt when the
    // signed-in state flips, which is exactly when it must be.
    return new AccountClient({ getToken: () => getToken() });
  }, [isSignedIn, getToken]);
}
