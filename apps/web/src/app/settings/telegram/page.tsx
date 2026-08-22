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

import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { useAuth } from '@clerk/nextjs';
import type {
  SymbolInfo,
  WatchlistDirection,
  WatchlistResponse,
} from '@trade-for-life/contracts';
import { useTelegramClient } from '@/hooks/useTelegramClient';
import { useAccountClient } from '@/hooks/useAccountClient';
import { ApiError, MarketDataClient } from '@/lib/api/marketData';
import type { WatchlistRow } from '@trade-for-life/contracts';
import { Select, type SelectOption } from '@/components/ui/Select';

const DIRECTION_OPTIONS: readonly SelectOption<WatchlistDirection>[] = [
  { value: 'BOTH', label: 'Cả hai' },
  { value: 'UP_ONLY', label: 'Chỉ TĂNG' },
  { value: 'DOWN_ONLY', label: 'Chỉ GIẢM' },
];

/**
 * The Telegram settings page is three sections:
 *   1. Link status — connect/revoke the Telegram account.
 *   2. Opt-out list — symbols the user wants to silence for general crossovers.
 *   3. Watchlist direction — per-symbol UP_ONLY / DOWN_ONLY / BOTH switch.
 *
 * Each section talks to its own API surface; the page is a thin layout
 * shell that hosts the three. The Vietnamese strings live inline so the
 * page renders without an i18n catalogue while we figure out whether the
 * rest of the app needs i18n at all.
 */
export default function TelegramSettingsPage() {
  const { isLoaded, isSignedIn, getToken } = useAuth();
  const telegram = useTelegramClient();
  const account = useAccountClient();

  // Clerk's getToken is a fresh function on every render, so it can't
  // be a useMemo dep. Mirror the same effect+ref dance as the client
  // hooks above: keep the latest token in a ref, build the client once
  // when sign-in flips, store in state.
  const getTokenRef = useRef(getToken);
  const [market, setMarket] = useState<MarketDataClient | null>(null);
  const lastMarketSignedIn = useRef<boolean | undefined>(undefined);
  useEffect(() => {
    getTokenRef.current = getToken;
  });
  useEffect(() => {
    if (lastMarketSignedIn.current === isSignedIn) return;
    lastMarketSignedIn.current = isSignedIn;
    if (!isSignedIn) {
      setMarket(null);
      return;
    }
    setMarket(new MarketDataClient({ getToken: () => getTokenRef.current() }));
  }, [isSignedIn]);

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

  // Opt-out list editor.
  const [optOut, setOptOut] = useState<string[]>([]);
  const [universe, setUniverse] = useState<SymbolInfo[]>([]);
  const [optOutSaving, setOptOutSaving] = useState(false);
  const [optOutError, setOptOutError] = useState<string | null>(null);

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
      setOptOut((s as { optOut?: string[] }).optOut ?? []);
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
    if (market) {
      void market.fetchUniverse({ minQuoteVolume24h: 100_000 }).then(setUniverse).catch(() => {});
    }
  }, [isLoaded, isSignedIn, market, loadStatus, loadWatchlist]);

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
          setOptOut((s as { optOut?: string[] }).optOut ?? []);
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

  const handleSaveOptOut = useCallback(async () => {
    if (!telegram) return;
    setOptOutSaving(true);
    setOptOutError(null);
    try {
      const s = await telegram.setOptOut(optOut);
      setStatus({
        linked: s.linked,
        chatIdMasked: s.chatIdMasked,
        linkedAt: s.linkedAt,
        revokedAt: s.revokedAt,
        optOutCount: s.optOutCount,
        optOut: (s as { optOut?: string[] }).optOut ?? optOut,
      });
    } catch (err) {
      if (err instanceof ApiError && err.code === 'opt_out_limit_exceeded') {
        setOptOutError('Danh sách tắt thông báo đã vượt quá 500 cặp. Vui lòng bỏ bớt.');
      } else {
        setOptOutError(toMessage(err));
      }
    } finally {
      setOptOutSaving(false);
    }
  }, [telegram, optOut]);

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

      <Section title="2. Cặp tắt thông báo chung">
        <p className="text-sm text-[var(--color-text-muted)] mb-2">
          Bạn sẽ không nhận cảnh báo cho các cặp này trên khung 1H, 4H, 1D. Watchlist vẫn
          nhận bình thường nếu bạn đã đánh dấu cặp đó.
        </p>
        <OptOutEditor
          universe={universe}
          value={optOut}
          onChange={setOptOut}
          onSave={handleSaveOptOut}
          saving={optOutSaving}
          error={optOutError}
        />
      </Section>

      <Section title="3. Hướng cho watchlist">
        <p className="text-sm text-[var(--color-text-muted)] mb-2">
          Mỗi cặp trong watchlist có thể chỉ nhận cảnh báo TĂNG, GIẢM, hoặc CẢ HAI.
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

function OptOutEditor({
  universe,
  value,
  onChange,
  onSave,
  saving,
  error,
}: {
  universe: SymbolInfo[];
  value: string[];
  onChange: (next: string[]) => void;
  onSave: () => void;
  saving: boolean;
  error: string | null;
}) {
  const [query, setQuery] = useState('');
  const sortedUniverse = useMemo(
    () => [...universe].sort((a, b) => a.symbol.localeCompare(b.symbol)),
    [universe],
  );
  const filteredUniverse = useMemo(() => {
    const q = query.trim().toUpperCase();
    if (!q) return sortedUniverse;
    return sortedUniverse.filter((s) => s.symbol.includes(q));
  }, [sortedUniverse, query]);
  const valueSet = useMemo(() => new Set(value), [value]);

  const toggle = (symbol: string) => {
    if (valueSet.has(symbol)) {
      onChange(value.filter((s) => s !== symbol));
    } else {
      onChange([...value, symbol]);
    }
  };

  return (
    <div>
      <input
        type="text"
        value={query}
        onChange={(e) => setQuery(e.target.value)}
        placeholder="Tìm cặp…"
        className="mb-2 w-full rounded border border-[var(--color-border-subtle)] bg-transparent px-3 py-1.5 text-sm text-[var(--color-text-primary)] placeholder:text-[var(--color-text-dim)] focus:outline-none focus:ring-1 focus:ring-[var(--color-accent)]"
      />
      <div className="max-h-64 overflow-y-auto rounded border border-[var(--color-border-subtle)] divide-y divide-[var(--color-hairline)]">
        {sortedUniverse.length === 0 ? (
          <p className="p-3 text-sm text-[var(--color-text-dim)]">Đang tải danh sách cặp…</p>
        ) : filteredUniverse.length === 0 ? (
          <p className="p-3 text-sm text-[var(--color-text-dim)]">Không tìm thấy cặp nào.</p>
        ) : (
          filteredUniverse.map((s) => (
            <label
              key={s.symbol}
              className="flex items-center gap-2 px-3 py-1.5 text-sm hover:bg-[var(--color-row-hover)]"
            >
              <input
                type="checkbox"
                checked={valueSet.has(s.symbol)}
                onChange={() => toggle(s.symbol)}
              />
              <span className="font-mono text-[var(--color-text-primary)]">{s.symbol}</span>
              <span className="text-[var(--color-text-dim)] text-xs">
                vol {formatVolume(s.quoteVolume24h)}
              </span>
            </label>
          ))
        )}
      </div>
      <p className="text-xs text-[var(--color-text-dim)] mt-1">
        Đã chọn: {value.length} / 500
      </p>
      <button
        onClick={onSave}
        disabled={saving}
        className="mt-2 rounded-md bg-[var(--color-accent)] px-3 py-1.5 text-white text-sm font-medium hover:bg-[var(--color-accent-hover)] disabled:cursor-not-allowed disabled:opacity-50"
      >
        {saving ? 'Đang lưu…' : 'Lưu'}
      </button>
      {error && <p className="text-sm text-[var(--color-down)] mt-2">{error}</p>}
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

function formatVolume(v: number): string {
  if (v >= 1_000_000) return `${(v / 1_000_000).toFixed(1)}M`;
  if (v >= 1_000) return `${(v / 1_000).toFixed(0)}K`;
  return v.toFixed(0);
}
