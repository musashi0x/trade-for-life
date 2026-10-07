'use client';

import { useEffect, useState } from 'react';
import { probeFuturesAvailable } from '@/lib/futures/availability';

/** Whether to show paper futures entry points: probed once per mount, hidden until known. */
export function useFuturesAvailable(): boolean {
  const [available, setAvailable] = useState(false);
  useEffect(() => {
    let live = true;
    void probeFuturesAvailable().then((ok) => {
      if (live) setAvailable(ok);
    });
    return () => {
      live = false;
    };
  }, []);
  return available;
}
