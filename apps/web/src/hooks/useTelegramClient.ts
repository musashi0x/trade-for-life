'use client';

import { useAuth } from '@clerk/nextjs';
import { useMemo } from 'react';
import { TelegramClient } from '@/lib/api/telegramClient';

/**
 * An API client bound to the signed-in session, or null when signed out.
 *
 * Mirrors useAccountClient so a settings page can call into the
 * /v1/telegram/* endpoints with the same `getToken` injection pattern
 * the rest of the web app uses.
 */
export function useTelegramClient(): TelegramClient | null {
  const { isSignedIn, getToken } = useAuth();

  return useMemo(() => {
    if (!isSignedIn) return null;
    return new TelegramClient({ getToken: () => getToken() });
  }, [isSignedIn, getToken]);
}
