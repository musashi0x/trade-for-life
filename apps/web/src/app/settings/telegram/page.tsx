'use client';

// React 19's `react-hooks/set-state-in-effect` rule flags any setState
// reachable from a useEffect callback. This page loads three independent
// API surfaces on sign-in and polls the link-status endpoint while a
// link is in flight — classic on-mount fetch + interval patterns. The
// recommended React 19 refactor is Suspense + `use()`, but that's a
// larger change that touches the data layer. For now the underlying
// cascading-renders bug is fixed by stabilizing the client hooks (so
// the loading effect deps don't churn), and we accept the lint rule's
// advisory by silencing it locally.
/* eslint-disable react-hooks/set-state-in-effect */

import { useCallback, useEffect, useState } from 'react';
import { useAuth } from '@clerk/nextjs';
import type {
  WatchlistDirection,
  WatchlistResponse,
} from '@trade-for-life/contracts';
import { useTelegramClient } from '@/hooks/useTelegramClient';
import { useAccountClient } from '@/hooks/useAccountClient';
import { ApiError } from '@/lib/api/marketData';
import type { WatchlistRow } from '@trade-for-life/contracts';
import { Select, type SelectOption } from '@/components/ui/Select';

const DIRECTION_OPTIONS: readonly SelectOption<WatchlistDirection>[] = [
  { value: 'BOTH', label: 'Cả hai' },
  { value: 'UP_ONLY', label: 'Chỉ TĂNG' },
  { value: 'DOWN_ONLY', label: 'Chỉ GIẢM' },
];

/**
 * The Telegram settings page is two sections:
 *   1. Link status — connect/revoke the Telegram account.
 *   2. Watchlist direction — per-symbol UP_ONLY / DOWN_ONLY / BOTH switch.
 *
 * Telegram alerts are watchlist-only, so the old opt-out list for general
 * crossovers is gone from the page. Each section talks to its own API
 * surface; the page is a thin layout shell. The Vietnamese strings live inline so the
 * page renders without an i18n catalogue while we figure out whether the
 * rest of the app needs i18n at all.
 */
export default function TelegramSettingsPage() {
  const { isLoaded, isSignedIn } = useAuth();
  const telegram = useTelegramClient();
  const account = useAccountClient();

  // Link status. undefined = not yet loaded; otherwise the API response.
  const [status, setStatus] = useState<{
    linked: boolean;
    chatIdMasked: string | null;
    linkedAt: string | null;
    revokedAt: string | null;
    optOutCount: number;
    optOut: string[];
  } | null>(null);
  const [statusError, setStatusError] = useState<string | null>(null);
  const [linking, setLinking] = useState(false);

  // Watchlist direction table.
  const [watchlist, setWatchlist] = useState<WatchlistResponse | null>(null);
  const [directionSaving, setDirectionSaving] = useState<string | null>(null);

  const loadStatus = useCallback(async () => {
    if (!telegram) return;
    setStatusError(null);
    try {
      const s = await telegram.getStatus();
      setStatus({
        linked: s.linked,
        chatIdMasked: s.chatIdMasked,
        linkedAt: s.linkedAt,
        revokedAt: s.revokedAt,
        optOutCount: s.optOutCount,
        optOut: (s as { optOut?: string[] }).optOut ?? [],
      });
    } catch (err) {
      setStatusError(toMessage(err));
    }
  }, [telegram]);

  const loadWatchlist = useCallback(async () => {
    if (!account) return;
    try {
      const w = await account.watchlist();
      // The account client returns the legacy {symbols, count, max} shape;
      // the settings page wants the row-level {rows, ...} shape. The
      // Go API does include rows on GET /v1/watchlist (per the Group 6
      // change); account.watchlist() returns the raw response and we
      // assert the shape here.
      const wAny = w as unknown as { rows?: Array<{ symbol: string; telegramDirection: WatchlistDirection }> } & {
        symbols: string[];
        count: number;
        max: number;
      };
      const rows: WatchlistRow[] = (wAny.rows ?? []).map((r) => ({
        symbol: r.symbol,
        telegramDirection: r.telegramDirection,
        enabledTimeframes: [],
        createdAt: '',
        updatedAt: '',
      }));
      setWatchlist({ rows, count: wAny.count });
    } catch {
      // silent: the table just shows empty
    }
  }, [account]);

  useEffect(() => {
    if (!isLoaded) return;
    if (!isSignedIn) {
      window.location.href = '/sign-in';
      return;
    }
    void loadStatus();
    void loadWatchlist();
  }, [isLoaded, isSignedIn, loadStatus, loadWatchlist]);

  // Poll the status endpoint while a link is in flight, so the page flips
  // to "linked" without requiring a manual refresh.
  useEffect(() => {
    if (!linking || !telegram) return;
    let cancelled = false;
    const tick = async () => {
      try {
        const s = await telegram.getStatus();
        if (cancelled) return;
        if (s.linked) {
          setStatus({
            linked: true,
            chatIdMasked: s.chatIdMasked,
            linkedAt: s.linkedAt,
            revokedAt: s.revokedAt,
            optOutCount: s.optOutCount,
            optOut: (s as { optOut?: string[] }).optOut ?? [],
          });
          setLinking(false);
        }
      } catch {
        // ignore: next tick will retry
      }
    };
    const handle = setInterval(tick, 3000);
    return () => {
      cancelled = true;
      clearInterval(handle);
    };
  }, [linking, telegram]);

  const handleCreateLink = useCallback(async () => {
    if (!telegram) return;
    setLinking(true);
    try {
      const link = await telegram.createLink();
      window.open(link.deepLink, '_blank', 'noopener,noreferrer');
    } catch (err) {
      setStatusError(toMessage(err));
      setLinking(false);
    }
  }, [telegram]);

  const handleRevokeLink = useCallback(async () => {
    if (!telegram) return;
    if (!confirm('Huỷ liên kết Telegram? Bạn sẽ không nhận cảnh báo nào nữa cho đến khi liên kết lại.')) {
      return;
    }
    try {
      await telegram.revokeLink();
      await loadStatus();
    } catch (err) {
      setStatusError(toMessage(err));
    }
  }, [telegram, loadStatus]);

  const handleSetDirection = useCallback(
    async (symbol: string, direction: WatchlistDirection) => {
      if (!telegram) return;
      setDirectionSaving(symbol);
      try {
        await telegram.setWatchlistDirection(symbol, direction);
        await loadWatchlist();
      } catch (err) {
        setStatusError(toMessage(err));
      } finally {
        setDirectionSaving(null);
      }
    },
    [telegram, loadWatchlist],
  );

  if (!isLoaded) {
    return <PageShell title="Cài đặt Telegram">Đang tải…</PageShell>;
  }

  return (
    <PageShell title="Cài đặt Telegram">
      <Section title="1. Liên kết tài khoản">
        <LinkStatus
          status={status}
          linking={linking}
          error={statusError}
          onCreateLink={handleCreateLink}
          onRevokeLink={handleRevokeLink}
        />
      </Section>

      <Section title="2. Hướng cho watchlist">
        <p className="text-sm text-[var(--color-text-muted)] mb-2">
          Chỉ các cặp trong watchlist mới gửi cảnh báo Telegram (khung 1H, 4H, 1D). Mỗi cặp có
          thể chỉ nhận cảnh báo TĂNG, GIẢM, hoặc CẢ HAI.
        </p>
        <WatchlistDirections
          watchlist={watchlist}
          onChange={handleSetDirection}
          saving={directionSaving}
        />
      </Section>
    </PageShell>
  );
}

function PageShell({ title, children }: { title: string; children: React.ReactNode }) {
  return (
    <main className="mx-auto h-full min-h-0 max-w-3xl overflow-y-auto px-4 py-8">
      <button
        type="button"
        onClick={() => (window.location.href = '/')}
        className="mb-4 inline-flex items-center gap-1 text-sm text-[var(--color-text-muted)] hover:text-[var(--color-text-primary)]"
      >
        <span aria-hidden="true">←</span>
        <span>Quay lại</span>
      </button>
      <h1 className="text-2xl font-semibold mb-6">{title}</h1>
      <div className="space-y-8">{children}</div>
    </main>
  );
}

function Section({ title, children }: { title: string; children: React.ReactNode }) {
  return (
    <section>
      <h2 className="text-lg font-medium mb-3">{title}</h2>
      {children}
    </section>
  );
}

function LinkStatus({
  status,
  linking,
  error,
  onCreateLink,
  onRevokeLink,
}: {
  status: { linked: boolean; chatIdMasked: string | null; linkedAt: string | null } | null;
  linking: boolean;
  error: string | null;
  onCreateLink: () => void;
  onRevokeLink: () => void;
}) {
  if (!status) {
    return <p className="text-sm text-[var(--color-text-muted)]">Đang tải trạng thái…</p>;
  }
  if (!status.linked) {
    return (
      <div>
        <button
          onClick={onCreateLink}
          disabled={linking}
          className="rounded-md bg-[var(--color-accent)] px-4 py-2 text-white text-sm font-medium hover:bg-[var(--color-accent-hover)] disabled:cursor-not-allowed disabled:opacity-50"
        >
          {linking ? 'Đang chờ bạn bấm Start trong Telegram…' : 'Liên kết ngay'}
        </button>
        <p className="text-xs text-[var(--color-text-dim)] mt-2">
          Mở Telegram, bấm Start, rồi quay lại đây. Trang sẽ tự cập nhật.
        </p>
        {error && <p className="text-sm text-[var(--color-down)] mt-2">{error}</p>}
      </div>
    );
  }
  return (
    <div>
      <p className="text-sm text-[var(--color-text-secondary)]">
        Đã liên kết: <span className="font-mono text-[var(--color-text-primary)]">{status.chatIdMasked}</span>
        {status.linkedAt && (
          <span className="text-[var(--color-text-dim)] ml-2">
            (từ {new Date(status.linkedAt).toLocaleString('vi-VN')})
          </span>
        )}
      </p>
      <button
        onClick={onRevokeLink}
        className="mt-2 rounded-md border border-[var(--color-down)] px-3 py-1.5 text-sm text-[var(--color-down)] hover:bg-[var(--color-surface-hover)]"
      >
        Huỷ liên kết
      </button>
    </div>
  );
}

function WatchlistDirections({
  watchlist,
  onChange,
  saving,
}: {
  watchlist: WatchlistResponse | null;
  onChange: (symbol: string, direction: WatchlistDirection) => void;
  saving: string | null;
}) {
  if (!watchlist || !watchlist.rows || watchlist.rows.length === 0) {
    return (
      <p className="text-sm text-[var(--color-text-dim)]">
        Watchlist của bạn đang trống. Đánh dấu cặp tiền từ bảng scanner trước.
      </p>
    );
  }
  return (
    <table className="w-full text-sm">
      <thead>
        <tr className="text-left text-[var(--color-text-muted)]">
          <th className="py-1 font-normal">Cặp</th>
          <th className="py-1 font-normal">Hướng</th>
        </tr>
      </thead>
      <tbody>
        {watchlist.rows.map((row) => (
          <tr key={row.symbol} className="border-t border-[var(--color-hairline)]">
            <td className="py-1 font-mono text-[var(--color-text-primary)]">{row.symbol}</td>
            <td className="py-1">
              <Select
                value={row.telegramDirection}
                options={DIRECTION_OPTIONS}
                onValueChange={(next) => onChange(row.symbol, next)}
                label={`Hướng cho ${row.symbol}`}
                disabled={saving === row.symbol}
                size="md"
              />
              {saving === row.symbol && (
                <span className="ml-2 text-xs text-[var(--color-text-dim)]">đang lưu…</span>
              )}
            </td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}

function toMessage(err: unknown): string {
  if (err instanceof ApiError) {
    return err.message || `Lỗi ${err.status}`;
  }
  if (err instanceof Error) {
    return err.message;
  }
  return 'Đã xảy ra lỗi';
}
