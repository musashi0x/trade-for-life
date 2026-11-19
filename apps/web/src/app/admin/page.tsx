'use client';

import { useEffect, useState } from 'react';
import Link from 'next/link';
import type { AdminUserListResponse } from '@trade-for-life/contracts';
import { useAdminClient } from '@/hooks/useAdminClient';
import { ApiError } from '@/lib/api/marketData';
import { AdminShell, NotFound, errorMessage, formatDate } from '@/components/admin/AdminShell';

const PAGE_SIZE = 50;

/** Every user, newest first, with what is stored for each. */
export default function AdminUsersPage() {
  const client = useAdminClient();
  const [query, setQuery] = useState('');
  const [submitted, setSubmitted] = useState('');
  const [offset, setOffset] = useState(0);
  const [data, setData] = useState<AdminUserListResponse | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [notFound, setNotFound] = useState(false);

  useEffect(() => {
    if (!client) return;
    let live = true;
    client
      .listUsers({ offset, limit: PAGE_SIZE, query: submitted })
      .then((res) => {
        if (!live) return;
        setData(res);
        setError(null);
      })
      .catch((err: unknown) => {
        if (!live) return;
        if (err instanceof ApiError && err.status === 404) setNotFound(true);
        else setError(errorMessage(err));
      });
    return () => {
      live = false;
    };
  }, [client, offset, submitted]);

  if (notFound) return <NotFound />;

  return (
    <AdminShell title="Users" subtitle={data ? `${data.totalCount} accounts` : 'Loading…'}>
      <form
        className="mb-4 flex gap-2"
        onSubmit={(e) => {
          e.preventDefault();
          setOffset(0);
          setSubmitted(query.trim());
        }}
      >
        <input
          type="search"
          aria-label="Search users by email or name"
          placeholder="Search email or name"
          value={query}
          onChange={(e) => setQuery(e.target.value)}
          className="min-w-0 flex-1 rounded-md border border-[var(--color-border-subtle)] bg-[var(--color-desk-field)] px-3 py-2 text-[14px] text-[var(--color-text-primary)] outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)]"
        />
        <button
          type="submit"
          className="rounded-md bg-[var(--color-accent)] px-4 py-2 text-[14px] font-semibold text-white focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)]"
        >
          Search
        </button>
      </form>

      {error && (
        <p role="alert" className="mb-3 text-[13px] text-[var(--color-ask)]">
          {error}
        </p>
      )}

      <div className="overflow-x-auto rounded-lg border border-[var(--color-border-subtle)]">
        <table className="w-full min-w-[720px] text-left text-[13px]">
          <thead className="text-[11px] uppercase tracking-[0.06em] text-[var(--color-text-faint)]">
            <tr className="border-b border-[var(--color-border-subtle)]">
              <th className="px-3 py-2 font-medium">User</th>
              <th className="px-3 py-2 font-medium">Joined</th>
              <th className="px-3 py-2 font-medium">Last sign-in</th>
              <th className="px-3 py-2 font-medium">Watchlist</th>
              <th className="px-3 py-2 font-medium">Futures</th>
              <th className="px-3 py-2 font-medium">Bot</th>
              <th className="px-3 py-2 font-medium">Telegram</th>
            </tr>
          </thead>
          <tbody>
            {data?.users.map((u) => (
              <tr
                key={u.id}
                className="border-b border-[var(--color-border-subtle)] last:border-0 hover:bg-[var(--color-row-hover)]"
              >
                <td className="px-3 py-2">
                  <Link
                    href={`/admin/users/${encodeURIComponent(u.id)}`}
                    className="font-medium text-[var(--color-text-primary)] hover:underline"
                  >
                    {u.email || u.id}
                  </Link>
                  <div className="flex flex-wrap items-center gap-1.5 text-[12px] text-[var(--color-text-dim)]">
                    {u.name && <span>{u.name}</span>}
                    {u.banned && <Badge tone="danger">Banned</Badge>}
                    {u.isAdmin && <Badge tone="accent">Admin</Badge>}
                  </div>
                </td>
                <td className="px-3 py-2 tabular-nums text-[var(--color-text-secondary)]">
                  {formatDate(u.createdAt)}
                </td>
                <td className="px-3 py-2 tabular-nums text-[var(--color-text-secondary)]">
                  {formatDate(u.lastSignInAt)}
                </td>
                <td className="px-3 py-2 tabular-nums">{u.hasSettings ? u.watchlistCount : '—'}</td>
                <td className="px-3 py-2 tabular-nums">
                  {u.futuresBalance ? `${Number(u.futuresBalance).toFixed(2)} USDT` : '—'}
                  {u.openFuturesPositions > 0 && (
                    <span className="ml-1 text-[12px] text-[var(--color-text-dim)]">
                      · {u.openFuturesPositions} open
                    </span>
                  )}
                </td>
                <td className="px-3 py-2">
                  {u.botEnabled ? (
                    <Badge tone="accent">On · {u.botTimeframe}</Badge>
                  ) : (
                    <span className="text-[var(--color-text-dim)]">Off</span>
                  )}
                </td>
                <td className="px-3 py-2">
                  {u.telegramLinked ? (
                    'Linked'
                  ) : (
                    <span className="text-[var(--color-text-dim)]">—</span>
                  )}
                </td>
              </tr>
            ))}
            {data && data.users.length === 0 && (
              <tr>
                <td colSpan={7} className="px-3 py-8 text-center text-[var(--color-text-dim)]">
                  No users match.
                </td>
              </tr>
            )}
          </tbody>
        </table>
      </div>

      {data && data.totalCount > PAGE_SIZE && (
        <div className="mt-4 flex items-center justify-end gap-2 text-[13px]">
          <button
            type="button"
            disabled={offset === 0}
            onClick={() => setOffset(Math.max(0, offset - PAGE_SIZE))}
            className="rounded-md border border-[var(--color-border-subtle)] px-3 py-1.5 disabled:opacity-40"
          >
            Previous
          </button>
          <span className="tabular-nums text-[var(--color-text-dim)]">
            {offset + 1}–{Math.min(offset + PAGE_SIZE, data.totalCount)} of {data.totalCount}
          </span>
          <button
            type="button"
            disabled={offset + PAGE_SIZE >= data.totalCount}
            onClick={() => setOffset(offset + PAGE_SIZE)}
            className="rounded-md border border-[var(--color-border-subtle)] px-3 py-1.5 disabled:opacity-40"
          >
            Next
          </button>
        </div>
      )}
    </AdminShell>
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
