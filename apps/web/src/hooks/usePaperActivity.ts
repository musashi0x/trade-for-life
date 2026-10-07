'use client';

import { useEffect, useRef } from 'react';
import type { PaperActivityEntry } from '@trade-for-life/contracts';
import type { PaperClient } from '@/lib/api/paperClient';
import {
  ACTIVITY_PAGE_LIMIT,
  createActivityPoller,
  sessionCursorStore,
} from '@/lib/paper/activityPoller';

/**
 * Polls `/v1/paper/activity` and calls `onChange` whenever new entries arrive, so the page
 * can refetch the account, orders and fills.
 *
 * Cadence: every 3s while the tab is visible, every 15s while hidden (see activityPoller).
 * The cursor lives in module memory keyed by `scopeKey` (the signed-in user id), so leaving
 * and re-entering /paper resumes where it left off. The first poll of a session starts at 0,
 * so a user with history triggers one redundant refetch on mount; that is the price of not
 * missing an entry that lands between the page's own initial load and the first poll.
 *
 * `onChange` is read through a ref, so passing a new function each render does not restart
 * the poller.
 */
export function usePaperActivity({
  client,
  scopeKey,
  enabled = true,
  onChange,
}: {
  client: PaperClient | null;
  scopeKey: string | null | undefined;
  enabled?: boolean;
  onChange: (entries: PaperActivityEntry[]) => void;
}): void {
  const onChangeRef = useRef(onChange);
  useEffect(() => {
    onChangeRef.current = onChange;
  });

  useEffect(() => {
    if (!client || !scopeKey || !enabled) return;
    const poller = createActivityPoller({
      fetchActivity: (after) => client.getActivity({ after, limit: ACTIVITY_PAGE_LIMIT }),
      onEntries: (entries) => onChangeRef.current(entries),
      isVisible: () => document.visibilityState !== 'hidden',
      subscribeVisibility: (listener) => {
        document.addEventListener('visibilitychange', listener);
        return () => document.removeEventListener('visibilitychange', listener);
      },
      cursorStore: sessionCursorStore(scopeKey),
    });
    poller.start();
    return () => poller.stop();
  }, [client, scopeKey, enabled]);
}
