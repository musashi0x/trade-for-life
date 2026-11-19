'use client';

import { useMemo, type ReactNode } from 'react';
import { useTokenSource } from '@/hooks/useAdminClient';
import { adminScopedFetch } from '@/lib/api/adminClient';
import { AccountClient } from '@/lib/api/accountClient';
import { PaperClient } from '@/lib/api/paperClient';
import { PaperFuturesClient } from '@/lib/api/paperFuturesClient';
import { TelegramClient } from '@/lib/api/telegramClient';
import { SignalsClient } from '@/lib/api/signalsClient';
import { ApiError } from '@/lib/api/marketData';
import { errorMessage } from '@/components/admin/AdminShell';

/** A section's data: undefined while loading, null when the feature is off (the API's 404). */
export type Loaded<T> = T | null | undefined;

/** The user's own clients, pointed at /v1/admin/users/:userId by the scoped fetch. */
export function useUserClients(userId: string) {
  const getToken = useTokenSource();
  return useMemo(() => {
    const fetchImpl = adminScopedFetch(userId);
    return {
      account: new AccountClient({ getToken, fetchImpl }),
      telegram: new TelegramClient({ getToken, fetchImpl }),
      paper: new PaperClient({ getToken, fetchImpl }),
      futures: new PaperFuturesClient({ getToken, fetchImpl }),
      // The public market-wide feed: not scoped, nothing in it identifies the user.
      signals: new SignalsClient({ getToken }),
    };
  }, [userId, getToken]);
}

export type UserClients = ReturnType<typeof useUserClients>;

/**
 * Resolves to null when the section has nothing to show: 404 (not set up for this user, or the
 * route is not mounted) and 503 (the feature is off, as Telegram answers). Any other failure is
 * reported and also resolves to null.
 */
export async function sectionResult<T>(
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

export function Term({ label, value }: { label: string; value: ReactNode }) {
  return (
    <>
      <dt className="text-[var(--color-text-dim)]">{label}</dt>
      <dd className="tabular-nums text-[var(--color-text-primary)]">{value}</dd>
    </>
  );
}

export function Terms({ children }: { children: ReactNode }) {
  return <dl className="grid grid-cols-[8rem_1fr] gap-y-1.5 text-[13px]">{children}</dl>;
}

export function Placeholder() {
  return <p className="text-[13px] text-[var(--color-text-dim)]">Loading…</p>;
}

export function Off({ children }: { children?: ReactNode }) {
  return (
    <p className="text-[13px] text-[var(--color-text-dim)]">
      {children ?? 'Not set up for this user, or off on this server.'}
    </p>
  );
}

export function ErrorLine({ message }: { message: string | null }) {
  if (!message) return null;
  return (
    <p role="alert" className="mb-3 text-[13px] text-[var(--color-ask)]">
      {message}
    </p>
  );
}

/** A plain button in the admin pages' quiet style. */
export const LINK_BUTTON =
  'rounded px-3 py-1 text-[12px] text-[var(--color-text-secondary)] hover:text-[var(--color-text-primary)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] disabled:opacity-50';

export function LoadOlder({
  onClick,
  busy,
  label = 'Load older',
}: {
  onClick: () => void;
  busy: boolean;
  label?: string;
}) {
  return (
    <div className="flex justify-center border-t border-[var(--color-desk-border)] p-2">
      <button type="button" onClick={onClick} disabled={busy} className={LINK_BUTTON}>
        {busy ? 'Loading…' : label}
      </button>
    </div>
  );
}
