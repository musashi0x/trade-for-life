'use client';

import { Suspense, useEffect, useState } from 'react';
import { usePathname, useRouter, useSearchParams } from 'next/navigation';
import type {
  AdminOverview,
  AdminUserFilter,
  AdminUserListResponse,
} from '@trade-for-life/contracts';
import { useAdminClient } from '@/hooks/useAdminClient';
import { ApiError } from '@/lib/api/marketData';
import { AdminShell, NotFound, errorMessage } from '@/components/admin/AdminShell';
import { AuditTab } from '@/components/admin/user/AuditTab';
import { OverviewStrip } from '@/components/admin/overview/OverviewStrip';
import { UserList } from '@/components/admin/overview/UserList';
import { Segmented } from '@/components/ui/Segmented';
import {
  USER_FILTERS,
  emptyMessage,
  filterApplied,
  isPostgresFilter,
  parseFilter,
  parsePage,
} from '@/lib/admin/overview';

const PAGE_SIZE = 50;

/**
 * The admin overview: totals, the user list with filters and search, and recent admin activity.
 * Filter, search and page live in `?filter=&q=&page=`, read inside a Suspense boundary as
 * `useSearchParams` requires.
 */
export default function AdminOverviewPage() {
  return (
    <Suspense fallback={null}>
      <Overview />
    </Suspense>
  );
}

function Overview() {
  const client = useAdminClient();
  const router = useRouter();
  const pathname = usePathname();
  const searchParams = useSearchParams();
  const filter = parseFilter(searchParams.get('filter'));
  const submitted = searchParams.get('q')?.trim() ?? '';
  const page = parsePage(searchParams.get('page'));
  const offset = (page - 1) * PAGE_SIZE;
  const searchOff = isPostgresFilter(filter);

  const [data, setData] = useState<AdminUserListResponse | null>(null);
  const [overview, setOverview] = useState<AdminOverview | null | undefined>(undefined);
  const [error, setError] = useState<string | null>(null);
  const [notFound, setNotFound] = useState(false);

  const navigate = (next: { filter?: AdminUserFilter | null; q?: string; page?: number }) => {
    const params = new URLSearchParams();
    const f = next.filter === undefined ? filter : next.filter;
    const q = next.q ?? submitted;
    const p = next.page ?? 1;
    if (f) params.set('filter', f);
    if (q && !isPostgresFilter(f)) params.set('q', q);
    if (p > 1) params.set('page', String(p));
    const suffix = params.size > 0 ? `?${params}` : '';
    router.replace(`${pathname}${suffix}`, { scroll: false });
  };

  useEffect(() => {
    if (!client) return;
    let live = true;
    client
      .getOverview()
      .then((res) => live && setOverview(res))
      .catch(() => live && setOverview(null));
    return () => {
      live = false;
    };
  }, [client]);

  useEffect(() => {
    if (!client) return;
    let live = true;
    client
      .listUsers({ offset, limit: PAGE_SIZE, query: searchOff ? '' : submitted, filter })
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
  }, [client, offset, submitted, filter, searchOff]);

  if (notFound) return <NotFound />;

  const applied = data ? filterApplied(filter, data.filter) : false;
  const filterLabel = USER_FILTERS.find((f) => f.value === filter)?.label;
  const subtitle = !data
    ? 'Loading…'
    : applied
      ? `${data.totalCount} ${filterLabel}${searchOff ? ' · by first activity' : ''}`
      : `${data.totalCount} accounts`;

  return (
    <AdminShell title="Users" subtitle={subtitle}>
      <OverviewStrip overview={overview} />

      <div className="mb-4 flex flex-col gap-3 md:flex-row md:items-start md:justify-between">
        <div className="max-w-full overflow-x-auto">
          <Segmented
            label="Filter users"
            value={filter ?? 'all'}
            options={USER_FILTERS}
            onChange={(v) => navigate({ filter: v === 'all' ? null : v })}
          />
        </div>
        {/* Keyed on the URL's search, so back/forward resets the box to it. */}
        <SearchBox
          key={submitted}
          initial={submitted}
          disabled={searchOff}
          onSearch={(q) => navigate({ q })}
        />
      </div>

      {error && (
        <p role="alert" className="mb-3 text-[13px] text-[var(--color-ask)]">
          {error}
        </p>
      )}

      {data && (
        <UserList
          users={data.users}
          empty={emptyMessage(applied ? filter : null, searchOff ? '' : submitted)}
        />
      )}

      {data && data.totalCount > PAGE_SIZE && (
        <div className="mt-4 flex items-center justify-end gap-2 text-[13px]">
          <button
            type="button"
            disabled={page === 1}
            onClick={() => navigate({ page: page - 1 })}
            className="rounded-md border border-[var(--color-border-subtle)] px-3 py-1.5 disabled:opacity-40"
          >
            Previous
          </button>
          <span className="tabular-nums text-[var(--color-text-dim)]">
            {Math.min(offset + 1, data.totalCount)}–{Math.min(offset + PAGE_SIZE, data.totalCount)}{' '}
            of {data.totalCount}
          </span>
          <button
            type="button"
            disabled={offset + PAGE_SIZE >= data.totalCount}
            onClick={() => navigate({ page: page + 1 })}
            className="rounded-md border border-[var(--color-border-subtle)] px-3 py-1.5 disabled:opacity-40"
          >
            Next
          </button>
        </div>
      )}

      <div className="mt-8">
        <AuditTab admin={client} />
      </div>
    </AdminShell>
  );
}

function SearchBox({
  initial,
  disabled,
  onSearch,
}: {
  initial: string;
  disabled: boolean;
  onSearch: (query: string) => void;
}) {
  const [query, setQuery] = useState(initial);
  return (
    <form
      className="flex min-w-0 flex-col gap-1 md:w-[22rem]"
      onSubmit={(e) => {
        e.preventDefault();
        onSearch(query.trim());
      }}
    >
      <div className="flex gap-2">
        <input
          type="search"
          aria-label="Search users by email or name"
          aria-describedby={disabled ? 'search-off' : undefined}
          placeholder="Search email or name"
          value={disabled ? '' : query}
          disabled={disabled}
          onChange={(e) => setQuery(e.target.value)}
          className="min-w-0 flex-1 rounded-md border border-[var(--color-border-subtle)] bg-[var(--color-desk-field)] px-3 py-2 text-[14px] text-[var(--color-text-primary)] outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] disabled:opacity-50"
        />
        <button
          type="submit"
          disabled={disabled}
          className="rounded-md bg-[var(--color-accent)] px-4 py-2 text-[14px] font-semibold text-white focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] disabled:opacity-50"
        >
          Search
        </button>
      </div>
      {disabled && (
        <p id="search-off" className="text-[12px] text-[var(--color-text-dim)]">
          Search works with All and Banned only.
        </p>
      )}
    </form>
  );
}
