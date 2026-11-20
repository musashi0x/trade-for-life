'use client';

import Link from 'next/link';
import type { AdminUserRow } from '@trade-for-life/contracts';
import { formatDate } from '@/components/admin/AdminShell';
import { signedClass } from '@/components/futures/BotTables';
import { formatQuote } from '@/lib/paper/decimal';
import { pnlText } from '@/lib/admin/overview';

/** The user list: a table from 640px up, one card per user below it. */
export function UserList({ users, empty }: { users: AdminUserRow[]; empty: string }) {
  if (users.length === 0) {
    return (
      <p className="rounded-lg border border-[var(--color-border-subtle)] px-3 py-8 text-center text-[13px] text-[var(--color-text-dim)]">
        {empty}
      </p>
    );
  }
  return (
    <>
      <div className="hidden overflow-x-auto rounded-lg border border-[var(--color-border-subtle)] sm:block">
        <table className="w-full min-w-[720px] text-left text-[13px]">
          <thead className="text-[11px] uppercase tracking-[0.06em] text-[var(--color-text-faint)]">
            <tr className="border-b border-[var(--color-border-subtle)]">
              <th className="px-3 py-2 font-medium">User</th>
              <th className="px-3 py-2 font-medium">Last sign-in</th>
              <th className="px-3 py-2 text-right font-medium">Watchlist</th>
              <th className="px-3 py-2 text-right font-medium">Futures</th>
              <th className="px-3 py-2 font-medium">Bot</th>
              <th className="px-3 py-2 text-right font-medium">Bot PnL (retained)</th>
              <th className="px-3 py-2 font-medium">Telegram</th>
            </tr>
          </thead>
          <tbody>
            {users.map((u) => (
              <tr
                key={u.id}
                className="border-b border-[var(--color-border-subtle)] align-top last:border-0 hover:bg-[var(--color-row-hover)]"
              >
                <td className="px-3 py-2">
                  <UserCell u={u} />
                </td>
                <td className="px-3 py-2 tabular-nums text-[var(--color-text-secondary)]">
                  {u.clerkMissing ? '—' : formatDate(u.lastSignInAt)}
                </td>
                <td className="px-3 py-2 text-right tabular-nums">
                  {u.hasSettings ? u.watchlistCount : '—'}
                </td>
                <td className="px-3 py-2 text-right tabular-nums">
                  <Futures u={u} />
                </td>
                <td className="px-3 py-2">
                  <BotState u={u} />
                </td>
                <td className="px-3 py-2 text-right tabular-nums">
                  <BotPnl u={u} />
                </td>
                <td className="px-3 py-2">
                  <Telegram u={u} />
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>

      <ul className="space-y-2 sm:hidden">
        {users.map((u) => (
          <li
            key={u.id}
            className="rounded-xl border border-[var(--color-border-subtle)] bg-[var(--color-desk-panel)] p-3 text-[13px]"
          >
            <UserCell u={u} />
            <dl className="mt-2 grid grid-cols-2 gap-x-3 gap-y-1.5">
              <Field label="Last sign-in">
                {u.clerkMissing ? '—' : formatDate(u.lastSignInAt)}
              </Field>
              <Field label="Watchlist">{u.hasSettings ? u.watchlistCount : '—'}</Field>
              <Field label="Futures">
                <Futures u={u} />
              </Field>
              <Field label="Telegram">
                <Telegram u={u} />
              </Field>
              <Field label="Bot">
                <BotState u={u} />
              </Field>
              <Field label="Bot PnL (retained)">
                <BotPnl u={u} />
              </Field>
            </dl>
          </li>
        ))}
      </ul>
    </>
  );
}

function UserCell({ u }: { u: AdminUserRow }) {
  return (
    <div className="min-w-0">
      <Link
        href={`/admin/users/${encodeURIComponent(u.id)}`}
        className="break-all font-medium text-[var(--color-text-primary)] hover:underline"
      >
        {u.email || u.id}
      </Link>
      <div className="mt-0.5 flex flex-wrap items-center gap-1.5 text-[12px] text-[var(--color-text-dim)]">
        {u.name && <span>{u.name}</span>}
        {u.clerkMissing ? (
          <span>Deleted in Clerk</span>
        ) : (
          <span>Joined {formatDate(u.createdAt)}</span>
        )}
        {u.banned && <Badge tone="danger">Banned</Badge>}
        {u.isAdmin && <Badge tone="accent">Admin</Badge>}
      </div>
    </div>
  );
}

function Futures({ u }: { u: AdminUserRow }) {
  if (!u.futuresBalance) return <span className="text-[var(--color-text-dim)]">—</span>;
  return (
    <>
      <span>{formatQuote(u.futuresBalance)} USDT</span>
      {u.openFuturesPositions > 0 && (
        <span className="block text-[12px] text-[var(--color-text-dim)]">
          {u.openFuturesPositions} open
        </span>
      )}
    </>
  );
}

function BotState({ u }: { u: AdminUserRow }) {
  return (
    <span className="inline-flex flex-wrap items-center gap-1.5">
      {u.botEnabled ? (
        <Badge tone="accent">On · {u.botTimeframe}</Badge>
      ) : (
        <span className="text-[var(--color-text-dim)]">Off</span>
      )}
      {u.openBotPositions > 0 && (
        <span className="tabular-nums text-[12px] text-[var(--color-text-secondary)]">
          {u.openBotPositions} open
        </span>
      )}
    </span>
  );
}

function BotPnl({ u }: { u: AdminUserRow }) {
  if (u.botNetPnl == null) return <span className="text-[var(--color-text-dim)]">—</span>;
  return (
    <>
      <span className={signedClass(u.botNetPnl)}>{pnlText(u.botNetPnl)}</span>
      <span className="block text-[12px] text-[var(--color-text-dim)]">
        {u.botTradeCount} {u.botTradeCount === 1 ? 'trade' : 'trades'}
      </span>
    </>
  );
}

function Telegram({ u }: { u: AdminUserRow }) {
  return u.telegramLinked ? (
    <span>Linked</span>
  ) : (
    <span className="text-[var(--color-text-dim)]">—</span>
  );
}

function Field({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div className="min-w-0">
      <dt className="text-[11px] text-[var(--color-text-faint)]">{label}</dt>
      <dd className="tabular-nums text-[var(--color-text-primary)]">{children}</dd>
    </div>
  );
}

function Badge({ tone, children }: { tone: 'danger' | 'accent'; children: React.ReactNode }) {
  const color =
    tone === 'danger'
      ? 'text-[var(--color-ask)] border-[var(--color-ask)]'
      : 'text-[var(--color-accent)] border-[var(--color-accent)]';
  return (
    <span className={`rounded-full border px-1.5 text-[11px] font-medium ${color}`}>
      {children}
    </span>
  );
}
