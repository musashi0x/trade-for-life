'use client';

// The on-mount load sets state only after its requests resolve, which the set-state-in-effect
// rule cannot see through; same trade-off as src/app/settings/telegram/page.tsx.
/* eslint-disable react-hooks/set-state-in-effect */

import { useCallback, useEffect, useMemo, useState } from 'react';
import { useParams } from 'next/navigation';
import type {
  AdminAuditEntry,
  AdminUser,
  PaperAccount,
  PaperFuturesAccount,
  PaperFuturesPosition,
  SignalBotConfig,
  SignalBotDecision,
  SignalBotTradesResponse,
  TelegramLinkStatus,
} from '@trade-for-life/contracts';
import { useAdminClient, useTokenSource } from '@/hooks/useAdminClient';
import { adminScopedFetch } from '@/lib/api/adminClient';
import { AccountClient } from '@/lib/api/accountClient';
import { PaperClient } from '@/lib/api/paperClient';
import { PaperFuturesClient } from '@/lib/api/paperFuturesClient';
import { TelegramClient } from '@/lib/api/telegramClient';
import { ApiError } from '@/lib/api/marketData';
import { BotSettingsForm } from '@/components/futures/BotSettingsForm';
import { toBotDraft, type BotDraft } from '@/lib/futures/bot';
import {
  AdminShell,
  NotFound,
  Section,
  errorMessage,
  formatDate,
} from '@/components/admin/AdminShell';
import { ConfirmDialog } from '@/components/admin/ConfirmDialog';
import { SECONDARY_BUTTON } from '@/components/trade/ResetAccountDialog';

/** A section's data: undefined while loading, null when the feature is off (the API's 404). */
type Loaded<T> = T | null | undefined;

const FIELD =
  'block w-full rounded-md border border-[var(--color-border-subtle)] bg-[var(--color-desk-field)] px-3 py-2 font-mono text-[12px] text-[var(--color-text-primary)] outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)]';

/** Everything stored for one user, with the admin write actions. */
export default function AdminUserPage() {
  const { userId } = useParams<{ userId: string }>();
  const admin = useAdminClient();
  const getToken = useTokenSource();

  // The user's own clients, pointed at /v1/admin/users/:userId by the scoped fetch.
  const clients = useMemo(() => {
    const fetchImpl = adminScopedFetch(userId);
    return {
      account: new AccountClient({ getToken, fetchImpl }),
      telegram: new TelegramClient({ getToken, fetchImpl }),
      paper: new PaperClient({ getToken, fetchImpl }),
      futures: new PaperFuturesClient({ getToken, fetchImpl }),
    };
  }, [userId, getToken]);

  const [user, setUser] = useState<AdminUser | null>(null);
  const [userMissing, setUserMissing] = useState(false);
  const [notice, setNotice] = useState<string | null>(null);

  const [settingsText, setSettingsText] = useState<Loaded<string>>(undefined);
  const [watchText, setWatchText] = useState<Loaded<string>>(undefined);
  const [telegram, setTelegram] = useState<Loaded<TelegramLinkStatus>>(undefined);
  const [paper, setPaper] = useState<Loaded<PaperAccount>>(undefined);
  const [futures, setFutures] = useState<Loaded<PaperFuturesAccount>>(undefined);
  const [positions, setPositions] = useState<PaperFuturesPosition[]>([]);
  const [bot, setBot] = useState<Loaded<SignalBotConfig>>(undefined);
  const [draft, setDraft] = useState<BotDraft | null>(null);
  const [decisions, setDecisions] = useState<SignalBotDecision[]>([]);
  const [trades, setTrades] = useState<SignalBotTradesResponse | null>(null);
  const [audit, setAudit] = useState<AdminAuditEntry[]>([]);

  const loadAudit = useCallback(async () => {
    if (!admin) return;
    const res = await admin.listAudit({ target: userId, limit: 20 }).catch(() => null);
    if (res) setAudit(res.entries);
  }, [admin, userId]);

  const load = useCallback(async () => {
    if (!admin) return;
    try {
      setUser(await admin.getUser(userId));
    } catch (err) {
      if (err instanceof ApiError && err.status === 404) {
        setUserMissing(true);
        return;
      }
      setNotice(errorMessage(err));
    }
    // Each section fails on its own: one feature off or failing must not blank the page or
    // turn a successful action into an error.
    const orOff = <T,>(p: Promise<T>) => sectionResult(p, setNotice);
    await Promise.all([
      orOff(clients.account.settings()).then((r) =>
        setSettingsText(r ? JSON.stringify(r.settings, null, 2) : r),
      ),
      orOff(clients.account.watchlist()).then((r) => setWatchText(r ? r.symbols.join(', ') : r)),
      orOff(clients.telegram.getStatus()).then(setTelegram),
      orOff(clients.paper.getAccount()).then(setPaper),
      orOff(clients.futures.getAccount()).then(setFutures),
      orOff(clients.futures.listPositions()).then((r) => setPositions(r?.positions ?? [])),
      orOff(clients.futures.getBotConfig()).then((c) => {
        setBot(c);
        setDraft(c ? toBotDraft(c) : null);
      }),
      orOff(clients.futures.listBotDecisions({ limit: 10 })).then((r) =>
        setDecisions(r?.decisions ?? []),
      ),
      orOff(clients.futures.listBotTrades()).then((r) => setTrades(r ?? null)),
      loadAudit(),
    ]);
  }, [admin, clients, userId, loadAudit]);

  useEffect(() => {
    void load();
  }, [load]);

  // A 404 on /users/:id is either "not an admin" or "no such user"; both read as Not found.
  if (userMissing) return <NotFound />;

  const confirmText = user?.email || userId;
  const run = async (action: () => Promise<unknown>, done: string): Promise<string | null> => {
    try {
      await action();
      setNotice(done);
      await load();
      return null;
    } catch (err) {
      return errorMessage(err);
    }
  };

  return (
    <AdminShell
      back
      title={user?.email || userId}
      subtitle={user ? [user.name, user.id].filter(Boolean).join(' · ') : 'Loading…'}
      actions={
        user &&
        !user.isAdmin &&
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
        ))
      }
    >
      <p aria-live="polite" className="mb-3 min-h-5 text-[13px] text-[var(--color-text-secondary)]">
        {notice}
      </p>

      <div className="grid gap-4 lg:grid-cols-2">
        <Section title="Profile">
          {user ? (
            <dl className="grid grid-cols-[8rem_1fr] gap-y-1.5 text-[13px]">
              <Term label="Status" value={user.banned ? 'Banned' : 'Active'} />
              <Term label="Role" value={user.isAdmin ? 'Admin' : 'User'} />
              <Term label="Joined" value={formatDate(user.createdAt)} />
              <Term label="Last sign-in" value={formatDate(user.lastSignInAt)} />
            </dl>
          ) : (
            <Placeholder />
          )}
        </Section>

        <Section
          title="Telegram"
          actions={
            telegram?.linked && (
              <ConfirmDialog
                trigger="Unlink…"
                title="Unlink Telegram?"
                description="The bot stops sending this user alerts until they link again."
                confirmText={confirmText}
                actionLabel="Unlink"
                onConfirm={() => run(() => clients.telegram.revokeLink(), 'Telegram unlinked.')}
              />
            )
          }
        >
          {telegram === undefined ? (
            <Placeholder />
          ) : telegram === null ? (
            <Off />
          ) : (
            <dl className="grid grid-cols-[8rem_1fr] gap-y-1.5 text-[13px]">
              <Term
                label="Linked"
                value={telegram.linked ? `Yes, chat ${telegram.chatIdMasked ?? ''}` : 'No'}
              />
              <Term label="Since" value={formatDate(telegram.linkedAt)} />
              <Term label="Directions set" value={String(telegram.watchlistDirectedCount)} />
            </dl>
          )}
        </Section>

        <Section title="Scanner settings">
          {settingsText === undefined ? (
            <Placeholder />
          ) : settingsText === null ? (
            <Off />
          ) : (
            <JsonEditor
              value={settingsText}
              onChange={setSettingsText}
              onSave={(text) =>
                run(() => clients.account.saveSettings(JSON.parse(text)), 'Settings saved.')
              }
            />
          )}
        </Section>

        <Section title="Watchlist">
          {watchText === undefined ? (
            <Placeholder />
          ) : watchText === null ? (
            <Off />
          ) : (
            <SaveableText
              label="Symbols, separated by commas"
              value={watchText}
              onChange={setWatchText}
              onSave={(text) =>
                run(
                  () =>
                    clients.account.replaceWatchlist(
                      text
                        .split(/[\s,]+/)
                        .map((s) => s.trim().toUpperCase())
                        .filter(Boolean),
                    ),
                  'Watchlist saved.',
                )
              }
            />
          )}
        </Section>

        <Section
          title="Spot paper account"
          actions={
            paper && (
              <ConfirmDialog
                trigger="Reset…"
                title="Reset this paper account?"
                description="Cancels every open order, clears spot and futures positions and history, removes top-ups and restores the starting balance. It cannot be undone."
                confirmText={confirmText}
                actionLabel="Reset account"
                onConfirm={() => run(() => clients.paper.resetAccount(), 'Paper account reset.')}
              />
            )
          }
        >
          {paper === undefined ? (
            <Placeholder />
          ) : paper === null ? (
            <Off />
          ) : (
            <>
              <dl className="grid grid-cols-[8rem_1fr] gap-y-1.5 text-[13px]">
                <Term
                  label="Equity"
                  value={`${Number(paper.equity).toFixed(2)} USDT${paper.equityStale ? ' (stale)' : ''}`}
                />
                <Term label="Starting" value={`${Number(paper.startingBalance).toFixed(2)} USDT`} />
                <Term label="Top-ups" value={`${Number(paper.netDeposits).toFixed(2)} USDT`} />
                <Term label="Resets" value={String(paper.epoch - 1)} />
              </dl>
              <SmallTable
                head={['Asset', 'Free', 'Locked']}
                rows={paper.balances.map((b) => [b.asset, b.free, b.locked])}
              />
            </>
          )}
        </Section>

        <Section title="Futures">
          {futures === undefined ? (
            <Placeholder />
          ) : futures === null ? (
            <Off />
          ) : (
            <>
              <dl className="grid grid-cols-[8rem_1fr] gap-y-1.5 text-[13px]">
                <Term label="Wallet" value={`${Number(futures.walletBalance).toFixed(2)} USDT`} />
                <Term
                  label="Available"
                  value={`${Number(futures.availableBalance).toFixed(2)} USDT`}
                />
                <Term
                  label="Unrealized"
                  value={`${Number(futures.unrealizedPnl).toFixed(2)} USDT`}
                />
              </dl>
              <SmallTable
                head={['Symbol', 'Side', 'Qty', 'Entry', 'Lev', 'uPnL']}
                rows={positions.map((p) => [
                  p.symbol,
                  p.side,
                  p.quantity,
                  p.entryPrice,
                  `${p.leverage}×`,
                  p.unrealizedPnl ?? '—',
                ])}
                empty="No open positions."
              />
            </>
          )}
        </Section>
      </div>

      <div className="mt-4 grid gap-4 lg:grid-cols-[400px_minmax(0,1fr)]">
        <Section title="Signal bot">
          {bot === undefined ? (
            <Placeholder />
          ) : bot === null || !draft ? (
            <Off />
          ) : (
            <BotSettingsForm
              client={clients.futures}
              config={bot}
              draft={draft}
              onDraft={setDraft}
              onSaved={(next) => {
                setBot(next);
                setNotice('Bot settings saved.');
                void loadAudit();
              }}
            />
          )}
        </Section>

        <div className="flex min-w-0 flex-col gap-4">
          <Section title="Bot decisions">
            <SmallTable
              head={['Time', 'Symbol', 'TF', 'Dir', 'Status', 'Reason']}
              rows={decisions.map((d) => [
                formatDate(d.createdAt),
                d.symbol,
                d.timeframe,
                d.direction,
                d.status,
                d.reason ?? '',
              ])}
              empty="No decisions."
            />
            {trades && (
              <p className="mt-3 text-[13px] text-[var(--color-text-secondary)]">
                {trades.summary.trades} closed trades, {trades.summary.wins} wins, net{' '}
                {Number(trades.summary.netPnl).toFixed(2)} USDT
              </p>
            )}
          </Section>

          <Section title="Admin changes">
            <SmallTable
              head={['Time', 'Admin', 'Action']}
              rows={audit.map((a) => [formatDate(a.createdAt), a.actor, a.action])}
              empty="No admin changes."
            />
          </Section>
        </div>
      </div>
    </AdminShell>
  );
}

/**
 * Resolves to null when the section has nothing to show: 404 (not set up for this user, or the
 * route is not mounted) and 503 (the feature is off, as Telegram answers). Any other failure is
 * reported and also resolves to null.
 */
async function sectionResult<T>(
  p: Promise<T>,
  report: (message: string) => void,
): Promise<T | null> {
  try {
    return await p;
  } catch (err) {
    if (!(err instanceof ApiError && (err.status === 404 || err.status === 503))) {
      report(errorMessage(err));
    }
    return null;
  }
}

function Term({ label, value }: { label: string; value: string }) {
  return (
    <>
      <dt className="text-[var(--color-text-dim)]">{label}</dt>
      <dd className="tabular-nums text-[var(--color-text-primary)]">{value}</dd>
    </>
  );
}

function Placeholder() {
  return <p className="text-[13px] text-[var(--color-text-dim)]">Loading…</p>;
}

function Off() {
  return (
    <p className="text-[13px] text-[var(--color-text-dim)]">
      Not set up for this user, or off on this server.
    </p>
  );
}

function SmallTable({ head, rows, empty }: { head: string[]; rows: string[][]; empty?: string }) {
  if (rows.length === 0)
    return empty ? <p className="mt-3 text-[13px] text-[var(--color-text-dim)]">{empty}</p> : null;
  return (
    <div className="mt-3 overflow-x-auto">
      <table className="w-full text-left text-[12px]">
        <thead className="text-[11px] uppercase tracking-[0.06em] text-[var(--color-text-faint)]">
          <tr>
            {head.map((h) => (
              <th key={h} className="py-1 pr-3 font-medium">
                {h}
              </th>
            ))}
          </tr>
        </thead>
        <tbody className="tabular-nums text-[var(--color-text-secondary)]">
          {rows.map((r, i) => (
            <tr key={i} className="border-t border-[var(--color-border-subtle)]">
              {r.map((cell, j) => (
                <td key={j} className="py-1 pr-3">
                  {cell}
                </td>
              ))}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

function JsonEditor({
  value,
  onChange,
  onSave,
}: {
  value: string;
  onChange: (v: string) => void;
  onSave: (v: string) => Promise<string | null>;
}) {
  return (
    <SaveableText
      label="Settings document (validated by the server like the user's own save)"
      value={value}
      onChange={onChange}
      rows={14}
      validate={(text) => {
        try {
          JSON.parse(text);
          return null;
        } catch {
          return 'Not valid JSON.';
        }
      }}
      onSave={onSave}
    />
  );
}

function SaveableText({
  label,
  value,
  onChange,
  onSave,
  rows = 4,
  validate,
}: {
  label: string;
  value: string;
  onChange: (v: string) => void;
  onSave: (v: string) => Promise<string | null>;
  rows?: number;
  validate?: (v: string) => string | null;
}) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  return (
    <form
      onSubmit={async (e) => {
        e.preventDefault();
        const invalid = validate?.(value) ?? null;
        if (invalid) {
          setError(invalid);
          return;
        }
        setBusy(true);
        setError(await onSave(value));
        setBusy(false);
      }}
    >
      <label className="block text-[12px] text-[var(--color-text-dim)]">
        {label}
        <textarea
          value={value}
          onChange={(e) => onChange(e.target.value)}
          rows={rows}
          spellCheck={false}
          className={`mt-1 ${FIELD}`}
        />
      </label>
      <div className="mt-2 flex items-center justify-between gap-2">
        <p role="alert" className="min-h-4 text-[12px] text-[var(--color-ask)]">
          {error}
        </p>
        <button type="submit" disabled={busy} className={SECONDARY_BUTTON}>
          {busy ? 'Saving…' : 'Save'}
        </button>
      </div>
    </form>
  );
}
