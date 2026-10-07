'use client';

import { useEffect, useRef } from 'react';
import type { PaperFuturesActivityEntry } from '@trade-for-life/contracts';
import type { PaperFuturesClient } from '@/lib/api/paperFuturesClient';
import {
  ACTIVITY_PAGE_LIMIT,
  createActivityPoller,
  sessionCursorStore,
} from '@/lib/paper/activityPoller';

/**
 * Polls `/v1/paper/futures/activity` (3s visible, 15s hidden) and calls `onChange` with each
 * batch, so the futures view refetches after a fill, a liquidation or a funding payment the
 * worker made. Its cursor is kept apart from the spot feed's: both read one sequence, but each
 * feed filters it, so sharing a cursor would let one skip the other's entries.
 */
export function usePaperFuturesActivity({
  client,
  scopeKey,
  enabled = true,
  onChange,
}: {
  client: PaperFuturesClient | null;
  scopeKey: string | null | undefined;
  enabled?: boolean;
  onChange: (entries: PaperFuturesActivityEntry[]) => void;
}): void {
  const onChangeRef = useRef(onChange);
  useEffect(() => {
    onChangeRef.current = onChange;
  });

  useEffect(() => {
    if (!client || !scopeKey || !enabled) return;
    const poller = createActivityPoller<PaperFuturesActivityEntry>({
      fetchActivity: (after) => client.getActivity({ after, limit: ACTIVITY_PAGE_LIMIT }),
      onEntries: (entries) => onChangeRef.current(entries),
      isVisible: () => document.visibilityState !== 'hidden',
      subscribeVisibility: (listener) => {
        document.addEventListener('visibilitychange', listener);
        return () => document.removeEventListener('visibilitychange', listener);
      },
      cursorStore: sessionCursorStore(`${scopeKey}:futures`),
    });
    poller.start();
    return () => poller.stop();
  }, [client, scopeKey, enabled]);
}
