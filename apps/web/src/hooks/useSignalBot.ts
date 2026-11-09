'use client';

import { useCallback, useEffect, useState } from 'react';
import type {
  SignalBotConfig,
  SignalBotDecision,
  SignalBotTradesResponse,
} from '@trade-for-life/contracts';
import { ApiError } from '@/lib/api/marketData';
import type { PaperFuturesClient } from '@/lib/api/paperFuturesClient';
import { withBotDefaults } from '@/lib/futures/bot';

/** `disabled`: the server has the bot switched off (404). `failed`: the first load failed otherwise. */
export type SignalBotState = 'loading' | 'ready' | 'disabled' | 'failed';

const PAGE = 50;

/**
 * The signal bot's configuration, decision log and closed trades. `available` is true once the
 * bot answered, so the futures dock can hide its tab while loading and when it is switched off.
 */
export function useSignalBot(client: PaperFuturesClient | null) {
  const [state, setState] = useState<SignalBotState>('loading');
  const [config, setConfig] = useState<SignalBotConfig | null>(null);
  const [decisions, setDecisions] = useState<SignalBotDecision[]>([]);
  const [nextBefore, setNextBefore] = useState<string | null>(null);
  const [trades, setTrades] = useState<SignalBotTradesResponse | null>(null);
  const [loadingMore, setLoadingMore] = useState(false);

  // null: switched off (404); undefined: any other failure, which keeps what is shown.
  const load = useCallback(async () => {
    if (!client) return undefined;
    try {
      const [cfg, page, closed] = await Promise.all([
        client.getBotConfig(),
        client.listBotDecisions({ limit: PAGE }),
        // Optional: an API older than the web serves no trades, and that must not hide the bot.
        client.listBotTrades().catch(() => null),
      ]);
      return { cfg, page, closed };
    } catch (err) {
      return err instanceof ApiError && err.status === 404 ? null : undefined;
    }
  }, [client]);

  const apply = useCallback((result: Awaited<ReturnType<typeof load>>) => {
    if (result === undefined) {
      setState((s) => (s === 'loading' ? 'failed' : s));
      return;
    }
    if (result === null) {
      setState('disabled');
      return;
    }
    setState('ready');
    setConfig(withBotDefaults(result.cfg));
    setDecisions(result.page.decisions);
    setNextBefore(result.page.nextBefore);
    setTrades(result.closed);
  }, []);

  useEffect(() => {
    if (!client) return;
    let live = true;
    void load().then((result) => {
      if (live) apply(result);
    });
    return () => {
      live = false;
    };
  }, [client, load, apply]);

  const reload = useCallback(async () => apply(await load()), [load, apply]);

  const loadMore = useCallback(async () => {
    if (!client || !nextBefore) return;
    setLoadingMore(true);
    try {
      const page = await client.listBotDecisions({ before: nextBefore, limit: PAGE });
      setDecisions((d) => [...d, ...page.decisions]);
      setNextBefore(page.nextBefore);
    } finally {
      setLoadingMore(false);
    }
  }, [client, nextBefore]);

  const replaceConfig = useCallback((c: SignalBotConfig) => setConfig(withBotDefaults(c)), []);

  return {
    state,
    available: state === 'ready',
    config,
    decisions,
    trades,
    hasMore: nextBefore !== null,
    loadingMore,
    loadMore,
    reload,
    setConfig: replaceConfig,
  };
}
