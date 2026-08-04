'use client';

import { useAuth } from '@clerk/nextjs';
import { useEffect } from 'react';
import { accountStore } from '@/lib/storage/accountStore';
import { useAccountClient } from './useAccountClient';

/**
 * Binds the account store to the current session.
 *
 * Signing in switches the store to the backend and loads that account's state; signing out
 * switches it back to localStorage. Nothing carries across: those are different sets, and
 * leaving one user's watchlist visible after a sign-out would be both wrong and alarming.
 */
export function useAccountSync(): void {
  const { isLoaded, isSignedIn, userId } = useAuth();
  const client = useAccountClient();

  useEffect(() => {
    // Clerk reports signed-out before it has finished loading. Acting on that would switch
    // to anonymous mode for a moment on every page load, which reads as a flash of the
    // wrong watchlist.
    if (!isLoaded) return;

    if (isSignedIn && client) {
      void accountStore.useAccount(client);
    } else {
      accountStore.useAnonymous();
    }
    // userId is in the dependency list so switching accounts reloads rather than keeping
    // the previous account's state on screen.
  }, [isLoaded, isSignedIn, userId, client]);

  // Refocus is the cheapest reliable signal that a device which was offline may be back,
  // and that another device may have written something in the meantime. Both are handled
  // by the same pass: replay what this device failed to send, then adopt the server's view.
  useEffect(() => {
    const onVisible = () => {
      if (document.visibilityState === 'visible') void accountStore.refreshFromAccount();
    };
    document.addEventListener('visibilitychange', onVisible);
    window.addEventListener('focus', onVisible);
    window.addEventListener('online', onVisible);
    return () => {
      document.removeEventListener('visibilitychange', onVisible);
      window.removeEventListener('focus', onVisible);
      window.removeEventListener('online', onVisible);
    };
  }, []);
}
