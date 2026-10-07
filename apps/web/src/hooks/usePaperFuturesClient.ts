'use client';

// Same pattern, and the same reason for the rule override, as usePaperClient.
/* eslint-disable react-hooks/set-state-in-effect */

import { useAuth } from '@clerk/nextjs';
import { useEffect, useRef, useState } from 'react';
import { PaperFuturesClient } from '@/lib/api/paperFuturesClient';

/** A futures API client bound to the signed-in session, or null when signed out. */
export function usePaperFuturesClient(): PaperFuturesClient | null {
  const { isSignedIn, getToken } = useAuth();
  const getTokenRef = useRef(getToken);
  const [client, setClient] = useState<PaperFuturesClient | null>(null);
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
    setClient(new PaperFuturesClient({ getToken: () => getTokenRef.current() }));
  }, [isSignedIn]);

  return client;
}
