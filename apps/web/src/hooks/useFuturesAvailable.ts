'use client';

import { useEffect, useState } from 'react';
import { probeFuturesAvailable } from '@/lib/futures/availability';
import { usePaperFuturesClient } from './usePaperFuturesClient';

/** Whether to show paper futures entry points: probed once per signed-in session, hidden until known. */
export function useFuturesAvailable(): boolean {
  const client = usePaperFuturesClient();
  const [available, setAvailable] = useState(false);
  useEffect(() => {
    if (!client) return;
    let live = true;
    void probeFuturesAvailable(() => client.getPremiumIndex('BTCUSDT')).then((ok) => {
      if (live) setAvailable(ok);
    });
    return () => {
      live = false;
    };
  }, [client]);
  return available;
}
