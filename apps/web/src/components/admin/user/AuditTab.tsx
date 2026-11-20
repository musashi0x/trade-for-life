'use client';

import { useCallback, useEffect, useState } from 'react';
import Link from 'next/link';
import type { AdminAuditEntry } from '@trade-for-life/contracts';
import type { AdminClient } from '@/lib/api/adminClient';
import { Section, errorMessage, formatDate } from '@/components/admin/AdminShell';
import { Empty } from '@/components/futures/BotTables';
import { ErrorLine, LoadOlder, Placeholder } from './parts';

const PAGE = 25;

/**
 * Admin writes on this user, newest first, or on every user when `userId` is omitted (the
 * overview), where each entry also links its target. Actor and target ids show by email once
 * resolved (once per id), and each entry opens to its method, path and request body.
 */
export function AuditTab({
  admin,
  userId,
  refreshKey,
}: {
  admin: AdminClient | null;
  userId?: string;
  /** Changes after every admin write, so the newest entry appears. */
  refreshKey?: number;
}) {
  const [entries, setEntries] = useState<AdminAuditEntry[] | undefined>(undefined);
  const [next, setNext] = useState<number | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [names, setNames] = useState<Record<string, string>>({});

  useEffect(() => {
    if (!admin) return;
    let live = true;
    admin
      .listAudit({ target: userId, limit: PAGE })
      .then((res) => {
        if (!live) return;
        setEntries(res.entries);
        setNext(res.nextBefore);
      })
      .catch((err: unknown) => live && setError(errorMessage(err)));
    return () => {
      live = false;
    };
  }, [admin, userId, refreshKey]);

  // Resolve each actor (and, across users, target) id not looked up yet; a failed lookup keeps
  // showing the id.
  useEffect(() => {
    if (!admin || !entries) return;
    const ids = entries.flatMap((e) => (userId ? [e.actor] : [e.actor, e.target]));
    const missing = [...new Set(ids)].filter((id) => !(id in names));
    if (missing.length === 0) return;
    void Promise.all(
      missing.map((id) =>
        admin
          .getUser(id)
          .then((u) => [id, u.email || id] as const)
          .catch(() => [id, id] as const),
      ),
    ).then((pairs) => setNames((a) => ({ ...a, ...Object.fromEntries(pairs) })));
  }, [admin, entries, names, userId]);

  const loadOlder = useCallback(async () => {
    if (!admin || next === null) return;
    setBusy(true);
    try {
      const res = await admin.listAudit({ target: userId, before: next, limit: PAGE });
      setEntries((e) => [...(e ?? []), ...res.entries]);
      setNext(res.nextBefore);
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  }, [admin, userId, next]);

  return (
    <Section title={userId ? 'Admin changes' : 'Recent admin activity'}>
      <ErrorLine message={error} />
      {entries === undefined ? (
        <Placeholder />
      ) : entries.length === 0 ? (
        <Empty>
          {userId
            ? 'No admin has changed anything for this user.'
            : 'No admin has changed anything yet.'}
        </Empty>
      ) : (
        <ul className="divide-y divide-[var(--color-desk-border)] text-[13px]">
          {entries.map((e) => (
            <li key={e.id}>
              <details className="group py-2">
                <summary className="flex cursor-pointer list-none flex-wrap items-baseline gap-x-3 gap-y-1 rounded focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)]">
                  <span
                    aria-hidden="true"
                    className="text-[var(--color-text-dim)] group-open:rotate-90"
                  >
                    ›
                  </span>
                  <span className="tabular-nums text-[var(--color-text-secondary)]">
                    {formatDate(e.createdAt)}
                  </span>
                  <span className="font-medium text-[var(--color-text-primary)]">{e.action}</span>
                  {!userId && (
                    <Link
                      href={`/admin/users/${encodeURIComponent(e.target)}`}
                      className="min-w-0 truncate text-[var(--color-text-primary)] hover:underline"
                    >
                      {names[e.target] ?? e.target}
                    </Link>
                  )}
                  <span className="text-[var(--color-text-dim)]">
                    by {names[e.actor] ?? e.actor}
                  </span>
                </summary>
                <div className="mt-2 pl-5">
                  <p className="font-mono text-[12px] text-[var(--color-text-secondary)]">
                    {e.method} {e.path}
                  </p>
                  <pre className="mt-1 max-h-64 overflow-auto rounded bg-[var(--color-desk-field)] p-2 font-mono text-[12px] text-[var(--color-text-primary)]">
                    {e.request === null ? 'No request body' : JSON.stringify(e.request, null, 2)}
                  </pre>
                </div>
              </details>
            </li>
          ))}
        </ul>
      )}
      {next !== null && <LoadOlder onClick={() => void loadOlder()} busy={busy} />}
    </Section>
  );
}
