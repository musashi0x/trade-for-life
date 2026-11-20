'use client';

import Link from 'next/link';
import { useAuth } from '@clerk/nextjs';
import { ApiError } from '@/lib/api/marketData';

/** Page frame for the admin pages. Signed out it renders the same "Not found" a non-admin sees. */
export function AdminShell({
  title,
  subtitle,
  back,
  actions,
  children,
}: {
  title: string;
  subtitle?: string;
  back?: boolean;
  actions?: React.ReactNode;
  children: React.ReactNode;
}) {
  const { isLoaded, isSignedIn } = useAuth();
  if (isLoaded && !isSignedIn) return <NotFound />;

  return (
    <main className="h-full min-h-0 overflow-y-auto">
      <div className="mx-auto max-w-6xl px-4 pb-16 pt-6 sm:px-6">
        {back && (
          <Link
            href="/admin"
            className="text-[13px] text-[var(--color-text-dim)] hover:text-[var(--color-text-primary)]"
          >
            ← All users
          </Link>
        )}
        <header className="mb-6 mt-1 flex flex-wrap items-end justify-between gap-3">
          <div className="min-w-0">
            <h1 className="break-words text-[1.75rem] font-semibold leading-tight tracking-[-0.01em] text-[var(--color-text-primary)]">
              {title}
            </h1>
            {subtitle && (
              <p className="mt-1 text-[14px] text-[var(--color-text-dim)]">{subtitle}</p>
            )}
          </div>
          {actions && <div className="flex flex-wrap gap-2">{actions}</div>}
        </header>
        {children}
      </div>
    </main>
  );
}

/** What a non-admin sees: nothing that says the page exists. */
export function NotFound() {
  return (
    <main className="flex h-full min-h-[50vh] items-center justify-center px-4">
      <div className="text-center">
        <h1 className="text-[1.5rem] font-semibold text-[var(--color-text-primary)]">Not found</h1>
        <p className="mt-2 text-[14px] text-[var(--color-text-dim)]">
          <Link href="/" className="hover:underline">
            Back to the screener
          </Link>
        </p>
      </div>
    </main>
  );
}

/** A titled card on the user page. */
export function Section({
  title,
  actions,
  children,
}: {
  title: string;
  actions?: React.ReactNode;
  children: React.ReactNode;
}) {
  return (
    <section className="rounded-xl border border-[var(--color-border-subtle)] bg-[var(--color-desk-panel)] p-4">
      <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
        <h2 className="text-[15px] font-semibold text-[var(--color-text-primary)]">{title}</h2>
        {actions && <div className="flex flex-wrap gap-2">{actions}</div>}
      </div>
      {children}
    </section>
  );
}

/** One figure in a stat strip (`<dl>`); `title` explains it on hover. */
export function Stat({
  label,
  value,
  sub,
  tone,
  title,
}: {
  label: string;
  value: string;
  sub?: string;
  tone?: 'good' | 'bad';
  title?: string;
}) {
  const color =
    tone === 'good'
      ? 'text-[var(--color-bid)]'
      : tone === 'bad'
        ? 'text-[var(--color-ask)]'
        : 'text-[var(--color-text-primary)]';
  return (
    <div
      title={title}
      className="rounded-xl border border-[var(--color-border-subtle)] bg-[var(--color-desk-panel)] px-3 py-2.5"
    >
      <dt className="text-[12px] text-[var(--color-text-dim)]">{label}</dt>
      <dd className={`mt-0.5 text-[16px] font-semibold tabular-nums ${color}`}>{value}</dd>
      {sub && <dd className="mt-0.5 truncate text-[12px] text-[var(--color-text-dim)]">{sub}</dd>}
    </div>
  );
}

export function errorMessage(err: unknown): string {
  if (err instanceof ApiError) return err.message || `Request failed (${err.status})`;
  return err instanceof Error ? err.message : 'Request failed';
}

export function formatDate(iso: string | null | undefined): string {
  if (!iso) return '—';
  const d = new Date(iso);
  return Number.isNaN(d.getTime())
    ? '—'
    : d.toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' });
}
