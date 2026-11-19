'use client';

// The on-mount load sets state only after its requests resolve, which the set-state-in-effect
// rule cannot see through; same trade-off as src/app/settings/telegram/page.tsx.
/* eslint-disable react-hooks/set-state-in-effect */

import { Suspense, useCallback, useEffect, useState, type ReactNode } from 'react';
import { useParams, usePathname, useRouter, useSearchParams } from 'next/navigation';
import type {
  AdminUser,
  PaperAccount,
  PaperFuturesAccount,
  PaperFuturesOrder,
  SignalBotConfig,
  TelegramLinkStatus,
} from '@trade-for-life/contracts';
import { useAdminClient } from '@/hooks/useAdminClient';
import { ApiError } from '@/lib/api/marketData';
import { botPositions, withBotDefaults } from '@/lib/futures/bot';
import { formatQuote } from '@/lib/paper/decimal';
import { AdminShell, NotFound, errorMessage, formatDate } from '@/components/admin/AdminShell';
import { ConfirmDialog } from '@/components/admin/ConfirmDialog';
import { AuditTab } from '@/components/admin/user/AuditTab';
import { BotTab } from '@/components/admin/user/BotTab';
import { SettingsTab } from '@/components/admin/user/SettingsTab';
import { TraceTab } from '@/components/admin/user/TraceTab';
import { TradingTab } from '@/components/admin/user/TradingTab';
import {
  ErrorLine,
  sectionResult,
  useUserClients,
  type Loaded,
} from '@/components/admin/user/parts';

const TABS = [
  { id: 'bot', label: 'Bot' },
  { id: 'trading', label: 'Trading' },
  { id: 'trace', label: 'Signal trace' },
  { id: 'settings', label: 'Settings' },
  { id: 'audit', label: 'Audit' },
] as const;
type TabId = (typeof TABS)[number]['id'];

/** How long a success line stays before it clears itself. */
const NOTICE_MS = 6_000;

/**
 * One user, laid out for debugging: who they are and whether their bot can trade at a glance,
 * then a tab per area. The selected tab lives in `?tab=`, read inside a Suspense boundary as
 * the App Router requires.
 */
export default function AdminUserPage() {
  return (
    <Suspense fallback={null}>
      <UserPage />
    </Suspense>
  );
}

function UserPage() {
  const { userId } = useParams<{ userId: string }>();
  const admin = useAdminClient();
  const clients = useUserClients(userId);

  const [user, setUser] = useState<AdminUser | null>(null);
  const [userMissing, setUserMissing] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  // Bumped after every admin write, so tabs that show audited state reload.
  const [writes, setWrites] = useState(0);

  const [bot, setBot] = useState<Loaded<SignalBotConfig>>(undefined);
  const [futures, setFutures] = useState<Loaded<PaperFuturesAccount>>(undefined);
  const [futuresOrders, setFuturesOrders] = useState<PaperFuturesOrder[]>([]);
  const [paper, setPaper] = useState<Loaded<PaperAccount>>(undefined);
  const [telegram, setTelegram] = useState<Loaded<TelegramLinkStatus>>(undefined);

  const load = useCallback(async () => {
    if (!admin) return;
    try {
      setUser(await admin.getUser(userId));
    } catch (err) {
      if (err instanceof ApiError && err.status === 404) {
        setUserMissing(true);
        return;
      }
      setError(errorMessage(err));
    }
    // Each part fails on its own: one feature off or failing must not blank the page.
    const orOff = <T,>(p: Promise<T>) => sectionResult(p, setError);
    await Promise.all([
      orOff(clients.futures.getBotConfig()).then((c) => setBot(c && withBotDefaults(c))),
      orOff(clients.futures.getAccount()).then(setFutures),
      orOff(clients.futures.listOrders({ status: 'open' })).then((r) =>
        setFuturesOrders(r?.orders ?? []),
      ),
      orOff(clients.paper.getAccount()).then(setPaper),
      orOff(clients.telegram.getStatus()).then(setTelegram),
    ]);
  }, [admin, clients, userId]);

  useEffect(() => {
    void load();
  }, [load]);

  useEffect(() => {
    if (!notice) return;
    const id = window.setTimeout(() => setNotice(null), NOTICE_MS);
    return () => window.clearTimeout(id);
  }, [notice]);

  const report = useCallback(
    (message: string) => {
      setNotice(message);
      setWrites((n) => n + 1);
      void load();
    },
    [load],
  );

  /** Runs an audited write; resolves to null on success or to the message to show. */
  const run = useCallback(
    async (action: () => Promise<unknown>, done: string): Promise<string | null> => {
      setNotice(null);
      try {
        await action();
        report(done);
        return null;
      } catch (err) {
        return errorMessage(err);
      }
    },
    [report],
  );

  // A 404 on /users/:id is either "not an admin" or "no such user"; both read as Not found.
  if (userMissing) return <NotFound />;

  const confirmText = user?.email || userId;

  return (
    <AdminShell
      back
      title={user?.email || userId}
      subtitle={
        user
          ? [user.name, user.id, `last sign-in ${formatDate(user.lastSignInAt)}`]
              .filter(Boolean)
              .join(' · ')
          : 'Loading…'
      }
      actions={
        user && (
          <>
            {!user.isAdmin &&
              (user.banned ? (
                <ConfirmDialog
                  trigger="Unban…"
                  title="Unban this user?"
                  description="They can sign in again. Their signal bot stays off until they or you turn it on."
                  confirmText={confirmText}
                  actionLabel="Unban"
                  onConfirm={() => run(() => admin!.unban(userId), 'User unbanned.')}
                />
              ) : (
                <ConfirmDialog
                  trigger="Ban…"
                  title="Ban this user?"
                  description="Their signal bot is turned off, their sessions are revoked and they cannot sign in. A session token issued in the last minute may keep working until it expires. Telegram stays linked unless you unlink it."
                  confirmText={confirmText}
                  actionLabel="Ban user"
                  onConfirm={() => run(() => admin!.ban(userId), 'User banned.')}
                />
              ))}
            {paper && (
              <ConfirmDialog
                trigger="Reset paper…"
                title="Reset this paper account?"
                description="Cancels every open order, clears spot and futures positions and history, removes top-ups and restores the starting balance. It cannot be undone."
                confirmText={confirmText}
                actionLabel="Reset account"
                onConfirm={() => run(() => clients.paper.resetAccount(), 'Paper account reset.')}
              />
            )}
            {telegram?.linked && (
              <ConfirmDialog
                trigger="Unlink Telegram…"
                title="Unlink Telegram?"
                description="The bot stops sending this user alerts until they link again."
                confirmText={confirmText}
                actionLabel="Unlink"
                onConfirm={() => run(() => clients.telegram.revokeLink(), 'Telegram unlinked.')}
              />
            )}
          </>
        )
      }
    >
      <div aria-live="polite" className="-mt-3 mb-3 min-h-5 text-[13px] text-[var(--color-bid)]">
        {notice}
      </div>
      <ErrorLine message={error} />

      <StatStrip
        user={user}
        bot={bot}
        futures={futures}
        botHeld={futures ? botPositions(futures.positions, futuresOrders).length : null}
        telegram={telegram}
      />

      <Tabs
        render={(tab) => {
          switch (tab) {
            case 'trading':
              return (
                <TradingTab
                  key={writes}
                  clients={clients}
                  paper={paper}
                  futures={futures}
                  futuresOrders={futuresOrders}
                />
              );
            case 'trace':
              return <TraceTab clients={clients} bot={bot} />;
            case 'settings':
              return <SettingsTab clients={clients} telegram={telegram} run={run} />;
            case 'audit':
              return <AuditTab admin={admin} userId={userId} refreshKey={writes} />;
            default:
              return (
                <BotTab
                  // Remount after any admin write: a ban turns the bot off, and a stale draft
                  // carrying `enabled` must not be able to turn it back on.
                  key={writes}
                  clients={clients}
                  account={futures}
                  openOrders={futuresOrders}
                  onSaved={report}
                />
              );
          }
        }}
      />
    </AdminShell>
  );
}

function StatStrip({
  user,
  bot,
  futures,
  botHeld,
  telegram,
}: {
  user: AdminUser | null;
  bot: Loaded<SignalBotConfig>;
  futures: Loaded<PaperFuturesAccount>;
  botHeld: number | null;
  telegram: Loaded<TelegramLinkStatus>;
}) {
  const dash = (v: unknown) => (v === undefined ? '…' : '—');
  return (
    <dl className="mb-6 grid grid-cols-2 gap-2 sm:grid-cols-4">
      <Stat
        label="Account"
        value={user ? (user.banned ? 'Banned' : 'Active') : '…'}
        tone={user?.banned ? 'bad' : undefined}
        sub={
          user
            ? `${user.isAdmin ? 'Admin' : 'User'} · joined ${formatDate(user.createdAt)}`
            : undefined
        }
      />
      <Stat
        label="Signal bot"
        value={bot ? `${bot.enabled ? 'On' : 'Off'} · ${bot.timeframe}` : dash(bot)}
        tone={bot?.enabled ? 'good' : undefined}
        sub={
          bot ? (bot.symbolScope === 'WATCHLIST' ? 'Watchlist symbols' : 'Every symbol') : undefined
        }
      />
      <Stat
        label="Futures available"
        value={futures ? `${formatQuote(futures.availableBalance)} USDT` : dash(futures)}
        tone={futures && Number(futures.availableBalance) <= 0 ? 'bad' : undefined}
        sub={
          futures && bot && botHeld !== null
            ? `${botHeld} / ${bot.maxPositions} bot positions`
            : undefined
        }
      />
      <Stat
        label="Telegram"
        value={telegram ? (telegram.linked ? 'Linked' : 'Not linked') : dash(telegram)}
        sub={telegram?.linked ? `chat ${telegram.chatIdMasked ?? ''}` : undefined}
      />
    </dl>
  );
}

function Stat({
  label,
  value,
  sub,
  tone,
}: {
  label: string;
  value: string;
  sub?: string;
  tone?: 'good' | 'bad';
}) {
  const color =
    tone === 'good'
      ? 'text-[var(--color-bid)]'
      : tone === 'bad'
        ? 'text-[var(--color-ask)]'
        : 'text-[var(--color-text-primary)]';
  return (
    <div className="rounded-xl border border-[var(--color-border-subtle)] bg-[var(--color-desk-panel)] px-3 py-2.5">
      <dt className="text-[12px] text-[var(--color-text-dim)]">{label}</dt>
      <dd className={`mt-0.5 text-[16px] font-semibold tabular-nums ${color}`}>{value}</dd>
      {sub && <dd className="mt-0.5 truncate text-[12px] text-[var(--color-text-dim)]">{sub}</dd>}
    </div>
  );
}

function Tabs({ render }: { render: (tab: TabId) => ReactNode }) {
  const router = useRouter();
  const pathname = usePathname();
  const searchParams = useSearchParams();
  const requested = searchParams.get('tab');
  const active: TabId = TABS.find((t) => t.id === requested)?.id ?? 'bot';

  const select = (id: TabId) => {
    const params = new URLSearchParams(searchParams.toString());
    params.set('tab', id);
    router.replace(`${pathname}?${params.toString()}`, { scroll: false });
  };

  return (
    <>
      <div
        role="tablist"
        aria-label="User sections"
        className="flex gap-1 overflow-x-auto border-b border-[var(--color-border-subtle)]"
        onKeyDown={(e) => {
          if (e.key !== 'ArrowRight' && e.key !== 'ArrowLeft') return;
          const i = TABS.findIndex((t) => t.id === active);
          const next = TABS[(i + (e.key === 'ArrowRight' ? 1 : TABS.length - 1)) % TABS.length];
          if (!next) return;
          select(next.id);
          document.getElementById(`tab-${next.id}`)?.focus();
        }}
      >
        {TABS.map((tab) => {
          const selected = tab.id === active;
          return (
            <button
              key={tab.id}
              type="button"
              role="tab"
              id={`tab-${tab.id}`}
              aria-selected={selected}
              aria-controls={`panel-${tab.id}`}
              tabIndex={selected ? 0 : -1}
              onClick={() => select(tab.id)}
              className={`-mb-px shrink-0 whitespace-nowrap rounded-t px-4 py-2 text-[14px] font-medium focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] ${
                selected
                  ? 'border-b-2 border-[var(--color-accent)] text-[var(--color-text-primary)]'
                  : 'text-[var(--color-text-muted)] hover:text-[var(--color-text-primary)]'
              }`}
            >
              {tab.label}
            </button>
          );
        })}
      </div>
      <div
        role="tabpanel"
        id={`panel-${active}`}
        aria-labelledby={`tab-${active}`}
        className="mt-5"
      >
        {render(active)}
      </div>
    </>
  );
}
