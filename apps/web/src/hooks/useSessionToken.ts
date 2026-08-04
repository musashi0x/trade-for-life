'use client';

import { useAuth } from '@clerk/nextjs';
import { useCallback } from 'react';
import type { TokenSource } from '@/lib/api/marketData';

/**
 * The current session token, or null when signed out.
 *
 * Every API client takes one of these, including the market-data and screener clients:
 * those endpoints are public on a developer's machine and behind a session in production
 * (`REQUIRE_AUTH` on the API), and a client that always offers a token needs to know
 * nothing about which deployment it is talking to.
 *
 * Signed out it resolves to null rather than throwing — that is a supported state locally,
 * and in production the middleware has already redirected before any of this runs.
 */
export function useSessionToken(): TokenSource {
  const { getToken } = useAuth();

  // getToken is stable for a given session, so the identity of this callback is too, and
  // consumers can safely use it as an effect dependency.
  return useCallback(() => getToken(), [getToken]);
}
