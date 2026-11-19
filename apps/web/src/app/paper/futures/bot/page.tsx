'use client';

// Account marks are polled on an interval; the guarded setState calls after an await are
// invisible to React 19's `set-state-in-effect` rule, as on the futures page.
/* eslint-disable react-hooks/set-state-in-effect */

import { useCallback, useEffect, useState, type ReactNode } from 'react';
import Link from 'next/link';
import { useAuth } from '@clerk/nextjs';
import type {
  PaperFuturesAccount,
  PaperFuturesOrder,
  SignalBotConfig,
} from '@trade-for-life/contracts';
import { BotBacktest } from '@/components/futures/BotBacktest';
import { BotDecisionLog } from '@/components/futures/BotDecisionLog';
import { BotSettingsForm } from '@/components/futures/BotSettingsForm';
import { BotSummary } from '@/components/futures/BotSummary';
import { BotPositionsTable, BotTradesTable } from '@/components/futures/BotTables';
import { Notice } from '@/components/signals/Notice';
import { PANEL, PanelHeader } from '@/components/trade/Panel';
import { SkeletonRegion, Skeleton } from '@/components/ui/Skeleton';
import { usePaperFuturesClient } from '@/hooks/usePaperFuturesClient';
import { useSignalBot } from '@/hooks/useSignalBot';
import type { PaperFuturesClient } from '@/lib/api/paperFuturesClient';
import { botPositions, openPnl, toBotDraft, toBotRequest, type BotDraft } from '@/lib/futures/bot';
import { formatQuote } from '@/lib/paper/decimal';

/** How often open positions are re-marked while the tab is visible; the server computes the PnL. */
const ACCOUNT_REFRESH_MS = 5_000;

/**
 * The signal bot's own page: every setting with a risk preview on the left; performance, open
 * positions, the decision log, closed trades and the backtest on the right.
 */
export default function SignalBotPage() {
  const { isLoaded, isSignedIn } = useAuth();
  const client = usePaperFuturesClient();
  const bot = useSignalBot(client);

  if (isLoaded && !isSignedIn) {
    return (
      <Shell>
        <Notice title="Sign in to use the signal bot">
          The bot trades in your own paper futures wallet.
        </Notice>
      </Shell>
    );
  }
  if (bot.state === 'disabled') {
    return (
      <Shell>
        <Notice title="The signal bot is not enabled">
          This deployment has the signal bot or paper futures switched off. Nothing is wrong with
          your account.
        </Notice>
      </Shell>
    );
  }
  if (bot.state === 'failed') {
    return (
      <Shell>
        <Notice title="Could not load the bot">
          The API did not answer. Check your connection and reload the page.
        </Notice>
      </Shell>
    );
  }
  if (!bot.config) {
    return (
      <Shell>
        <SkeletonRegion
          label="Loading the signal bot"
          className="grid gap-3 lg:grid-cols-[400px_minmax(0,1fr)]"
        >
          <Skeleton className="h-[640px]" />
          <Skeleton className="h-[640px]" />
        </SkeletonRegion>
      </Shell>
    );
  }
  return <BotWorkspace client={client} bot={bot} config={bot.config} />;
}

function Shell({ children, actions }: { children: ReactNode; actions?: ReactNode }) {
  return (
    <main className="h-full min-h-0 overflow-y-auto bg-[var(--color-desk)]">
      <div className="mx-auto flex max-w-[1400px] flex-col gap-3 px-3 pb-12 pt-4">
        <header className="flex flex-wrap items-center gap-x-4 gap-y-2">
          <Link
            href="/paper/futures"
            className="rounded text-[13px] text-[var(--color-text-muted)] hover:text-[var(--color-text-primary)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)]"
          >
            ← Futures desk
          </Link>
          <h1 className="text-[18px] font-semibold text-[var(--color-text-primary)]">Signal bot</h1>
          {actions}
        </header>
        {children}
      </div>
    </main>
  );
}

function Section({
  title,
  right,
  children,
}: {
  title: ReactNode;
  right?: ReactNode;
  children: ReactNode;
}) {
  return (
    <section className={`${PANEL} overflow-hidden rounded`}>
      <PanelHeader title={title}>{right}</PanelHeader>
      {children}
    </section>
  );
}

function BotWorkspace({
  client,
  bot,
  config,
}: {
  client: PaperFuturesClient | null;
  bot: ReturnType<typeof useSignalBot>;
  config: SignalBotConfig;
}) {
  const [draft, setDraft] = useState<BotDraft>(() => toBotDraft(config));
  const [account, setAccount] = useState<PaperFuturesAccount | null>(null);
  const [openOrders, setOpenOrders] = useState<PaperFuturesOrder[]>([]);
  const [refreshing, setRefreshing] = useState(false);

  const refreshAccount = useCallback(async () => {
    if (!client) return;
    try {
      const [acct, open] = await Promise.all([
        client.getAccount(),
        client.listOrders({ status: 'open' }),
      ]);
      setAccount(acct);
      setOpenOrders(open.orders);
    } catch {
      // Positions are a view on top of the bot's own data, which still shows; the next poll retries.
    }
  }, [client]);

  useEffect(() => {
    void refreshAccount();
    const id = window.setInterval(() => {
      if (document.visibilityState === 'visible') void refreshAccount();
    }, ACCOUNT_REFRESH_MS);
    return () => window.clearInterval(id);
  }, [refreshAccount]);

  async function refreshAll() {
    setRefreshing(true);
    await Promise.all([bot.reload(), refreshAccount()]);
    setRefreshing(false);
  }

  const held = botPositions(account?.positions ?? [], openOrders);

  return (
    <Shell
      actions={
        <>
          <span
            className={`rounded px-2 py-0.5 text-[12px] font-semibold ${
              config.enabled
                ? 'bg-[color-mix(in_srgb,var(--color-bid)_15%,transparent)] text-[var(--color-bid)]'
                : 'bg-[var(--color-desk-field)] text-[var(--color-text-dim)]'
            }`}
          >
            {config.enabled ? 'Running' : 'Off'}
          </span>
          {config.updatedAt && (
            <span className="text-[12px] text-[var(--color-text-dim)]">
              saved{' '}
              {new Date(config.updatedAt).toLocaleString('en-GB', {
                dateStyle: 'medium',
                timeStyle: 'short',
              })}
            </span>
          )}
          <button
            type="button"
            onClick={() => void refreshAll()}
            disabled={refreshing}
            className="ml-auto rounded bg-[var(--color-desk-field)] px-3 py-1.5 text-[12px] text-[var(--color-text-primary)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] disabled:opacity-50"
          >
            {refreshing ? 'Refreshing…' : 'Refresh'}
          </button>
        </>
      }
    >
      <div className="grid items-start gap-3 lg:grid-cols-[400px_minmax(0,1fr)]">
        <div>
          <Section title="Settings">
            <BotSettingsForm
              client={client}
              config={config}
              draft={draft}
              onDraft={setDraft}
              onSaved={(next) => {
                bot.setConfig(next);
                void bot.reload();
              }}
            />
          </Section>
        </div>

        <div className="flex min-w-0 flex-col gap-3">
          <Section
            title="Performance"
            right={
              account && (
                <span className="text-[12px] text-[var(--color-text-dim)]">
                  Futures wallet{' '}
                  <span className="tabular-nums text-[var(--color-text-primary)]">
                    {formatQuote(account.availableBalance)} USDT
                  </span>{' '}
                  available
                </span>
              )
            }
          >
            <div className="p-3">
              <BotSummary open={openPnl(held.map((b) => b.position))} trades={bot.trades} />
            </div>
          </Section>

          <Section title={`Open positions (${held.length})`}>
            <BotPositionsTable positions={held} />
          </Section>

          <Section title="Decision log">
            <BotDecisionLog bot={bot} />
          </Section>

          <Section title={`Closed trades${bot.trades ? ` (${bot.trades.summary.trades})` : ''}`}>
            <BotTradesTable trades={bot.trades?.trades ?? []} />
          </Section>

          <Section title="Backtest these settings">
            <BotBacktest client={client} settings={toBotRequest(draft)} />
          </Section>
        </div>
      </div>
    </Shell>
  );
}
