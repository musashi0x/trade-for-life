'use client';

// React 19's `react-hooks/set-state-in-effect` rule flags any setState
// reachable from a useEffect callback. This page loads two independent
// API surfaces on sign-in and polls the link-status endpoint while a
// link is in flight — classic on-mount fetch + interval patterns. The
// recommended React 19 refactor is Suspense + `use()`, but that's a
// larger change that touches the data layer. For now the underlying
// cascading-renders bug is fixed by stabilizing the client hooks (so
// the loading effect deps don't churn), and we accept the lint rule's
// advisory by silencing it locally.
/* eslint-disable react-hooks/set-state-in-effect */

import { useCallback, useEffect, useMemo, useState } from 'react';
import Link from 'next/link';
import { useAuth } from '@clerk/nextjs';
import type { WatchlistDirection, WatchlistRow } from '@trade-for-life/contracts';
import { useTelegramClient } from '@/hooks/useTelegramClient';
import { useAccountClient } from '@/hooks/useAccountClient';
import { ApiError } from '@/lib/api/marketData';

const DIRECTION_OPTIONS: readonly { value: WatchlistDirection; label: string }[] = [
  { value: 'BOTH', label: 'Cả hai' },
  { value: 'UP_ONLY', label: 'Chỉ tăng' },
  { value: 'DOWN_ONLY', label: 'Chỉ giảm' },
];

/** The detector only evaluates these frames; see apps/api/internal/crossover. */
const ALERT_TIMEFRAMES = ['1h', '4h', '1d'] as const;
type AlertTimeframe = (typeof ALERT_TIMEFRAMES)[number];
const TIMEFRAME_MS: Record<AlertTimeframe, number> = {
  '1h': 3_600_000,
  '4h': 14_400_000,
  '1d': 86_400_000,
};

type LinkState = { linked: boolean; chatIdMasked: string | null; linkedAt: string | null };

/**
 * Telegram alert settings. Two working sections on the left (account link,
 * per-watchlist direction) and, on wide screens, a sticky preview of the
 * exact message the bot sends — built from the same template as
 * apps/api/internal/telegram/message.go so users see what they are
 * signing up for. Alerts are watchlist-only; there is no opt-out list.
 */
export default function TelegramSettingsPage() {
  const { isLoaded, isSignedIn } = useAuth();
  const telegram = useTelegramClient();
  const account = useAccountClient();

  // null = not yet loaded.
  const [status, setStatus] = useState<LinkState | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [linking, setLinking] = useState(false);
  const [deepLink, setDeepLink] = useState<string | null>(null);

  const [rows, setRows] = useState<WatchlistRow[] | null>(null);
  const [savingSymbol, setSavingSymbol] = useState<string | null>(null);
  const [previewSymbol, setPreviewSymbol] = useState<string | null>(null);

  const loadStatus = useCallback(async () => {
    if (!telegram) return;
    try {
      const s = await telegram.getStatus();
      setStatus({ linked: s.linked, chatIdMasked: s.chatIdMasked, linkedAt: s.linkedAt });
    } catch (err) {
      setError(toMessage(err));
    }
  }, [telegram]);

  const loadWatchlist = useCallback(async () => {
    if (!account) return;
    try {
      const w = await account.watchlist();
      // The account client returns the legacy {symbols, count, max} shape;
      // the Go API also includes row-level {rows} on GET /v1/watchlist, so
      // assert that shape here.
      const wAny = w as unknown as {
        rows?: Array<{ symbol: string; telegramDirection: WatchlistDirection }>;
      };
      setRows(
        (wAny.rows ?? []).map((r) => ({
          symbol: r.symbol,
          telegramDirection: r.telegramDirection,
          enabledTimeframes: [],
          createdAt: '',
          updatedAt: '',
        })),
      );
    } catch {
      // The section falls back to its empty state.
      setRows([]);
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
        if (cancelled || !s.linked) return;
        setStatus({ linked: true, chatIdMasked: s.chatIdMasked, linkedAt: s.linkedAt });
        setLinking(false);
        setDeepLink(null);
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
    setError(null);
    setLinking(true);
    try {
      const link = await telegram.createLink();
      setDeepLink(link.deepLink);
      window.open(link.deepLink, '_blank', 'noopener,noreferrer');
    } catch (err) {
      setError(toMessage(err));
      setLinking(false);
    }
  }, [telegram]);

  const handleCancelLink = useCallback(() => {
    setLinking(false);
    setDeepLink(null);
  }, []);

  const handleRevokeLink = useCallback(async () => {
    if (!telegram) return;
    setError(null);
    try {
      await telegram.revokeLink();
      await loadStatus();
    } catch (err) {
      setError(toMessage(err));
    }
  }, [telegram, loadStatus]);

  const handleSetDirection = useCallback(
    async (symbol: string, direction: WatchlistDirection) => {
      if (!telegram) return;
      setError(null);
      setSavingSymbol(symbol);
      // Optimistic: the segment moves immediately; a failure reloads the
      // server's value so the control never shows a direction that isn't saved.
      setRows((prev) =>
        prev?.map((r) => (r.symbol === symbol ? { ...r, telegramDirection: direction } : r)) ?? prev,
      );
      try {
        await telegram.setWatchlistDirection(symbol, direction);
      } catch (err) {
        setError(`Chưa lưu được hướng cho ${symbol}: ${toMessage(err)}`);
        await loadWatchlist();
      } finally {
        setSavingSymbol(null);
      }
    },
    [telegram, loadWatchlist],
  );

  const previewRow = useMemo(() => {
    if (!rows || rows.length === 0) return null;
    return rows.find((r) => r.symbol === previewSymbol) ?? rows[0] ?? null;
  }, [rows, previewSymbol]);

  const loading = !isLoaded || status === null;

  return (
    <main className="h-full min-h-0 overflow-y-auto">
      <div className="mx-auto max-w-6xl px-4 pb-16 pt-6 sm:px-6">
        <Link
          href="/"
          className="inline-flex items-center gap-1.5 rounded text-sm text-[var(--color-text-muted)] hover:text-[var(--color-text-primary)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)]"
        >
          <svg aria-hidden="true" viewBox="0 0 16 16" className="h-3.5 w-3.5" fill="none" stroke="currentColor" strokeWidth="1.75">
            <path d="M10 3 5 8l5 5" strokeLinecap="round" strokeLinejoin="round" />
          </svg>
          Scanner
        </Link>

        <header className="mt-5 flex flex-wrap items-start justify-between gap-4 border-b border-[var(--color-border-subtle)] pb-6">
          <div className="max-w-2xl">
            <h1 className="text-[1.75rem] font-semibold leading-tight tracking-[-0.01em] text-[var(--color-text-primary)]">
              Cảnh báo Telegram
            </h1>
            <p className="mt-2 text-[0.9375rem] leading-relaxed text-[var(--color-text-secondary)]">
              Bot nhắn cho bạn khi một cặp trong watchlist có EMA 7 cắt EMA 25 và nến kế tiếp giữ
              nguyên hướng cắt. Theo dõi khung 1H, 4H và 1D.
            </p>
          </div>
          <StatusPill loading={loading} linked={status?.linked ?? false} linking={linking} />
        </header>

        {error && (
          <div
            role="alert"
            className="mt-6 flex items-start justify-between gap-3 rounded-md border border-[color-mix(in_srgb,var(--color-down)_45%,transparent)] bg-[color-mix(in_srgb,var(--color-down)_10%,var(--color-surface))] px-4 py-3 text-sm text-[var(--color-text-primary)]"
          >
            <span>{error}</span>
            <button
              type="button"
              onClick={() => setError(null)}
              className="shrink-0 rounded text-[var(--color-text-muted)] hover:text-[var(--color-text-primary)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)]"
            >
              Đóng
            </button>
          </div>
        )}

        <div className="mt-8 grid gap-10 lg:grid-cols-[minmax(0,1fr)_22rem] lg:gap-12">
          <div className="min-w-0 space-y-10">
            <section aria-labelledby="tg-account">
              <SectionHeading id="tg-account" title="Tài khoản Telegram" />
              {loading ? (
                <Skeleton className="h-28" />
              ) : status.linked ? (
                <LinkedAccount status={status} onRevoke={handleRevokeLink} />
              ) : (
                <LinkSteps
                  linking={linking}
                  deepLink={deepLink}
                  onStart={handleCreateLink}
                  onCancel={handleCancelLink}
                />
              )}
            </section>

            <section aria-labelledby="tg-watchlist">
              <SectionHeading
                id="tg-watchlist"
                title="Cặp nhận cảnh báo"
                aside={rows && rows.length > 0 ? `${rows.length} cặp trong watchlist` : undefined}
              />
              <p className="-mt-1 mb-4 max-w-2xl text-sm leading-relaxed text-[var(--color-text-muted)]">
                Chỉ các cặp trong watchlist mới gửi cảnh báo. Chọn hướng bạn muốn nhận cho từng cặp.
              </p>
              {rows === null ? (
                <Skeleton className="h-40" />
              ) : rows.length === 0 ? (
                <EmptyWatchlist />
              ) : (
                <WatchlistDirections
                  rows={rows}
                  savingSymbol={savingSymbol}
                  activeSymbol={previewRow?.symbol ?? null}
                  onFocusRow={setPreviewSymbol}
                  onChange={handleSetDirection}
                />
              )}
              {status && !status.linked && rows && rows.length > 0 && (
                <p className="mt-3 text-sm text-[var(--color-text-muted)]">
                  Liên kết tài khoản Telegram ở trên để bắt đầu nhận các cảnh báo này.
                </p>
              )}
            </section>
          </div>

          <aside aria-labelledby="tg-preview" className="lg:sticky lg:top-6 lg:self-start">
            <AlertPreview row={previewRow} />
          </aside>
        </div>
      </div>
    </main>
  );
}

function SectionHeading({ id, title, aside }: { id: string; title: string; aside?: string }) {
  return (
    <div className="mb-4 flex items-baseline justify-between gap-3">
      <h2 id={id} className="text-base font-semibold text-[var(--color-text-primary)]">
        {title}
      </h2>
      {aside && <span className="text-sm text-[var(--color-text-dim)]">{aside}</span>}
    </div>
  );
}

function StatusPill({ loading, linked, linking }: { loading: boolean; linked: boolean; linking: boolean }) {
  if (loading) return <Skeleton className="h-8 w-40 rounded-full" />;
  const tone = linked ? 'var(--color-up)' : linking ? 'var(--color-warn)' : 'var(--color-text-dim)';
  const label = linked ? 'Đang nhận cảnh báo' : linking ? 'Đang chờ xác nhận' : 'Chưa liên kết';
  return (
    <span
      className="inline-flex items-center gap-2 rounded-full border px-3 py-1.5 text-sm font-medium"
      style={{
        color: tone,
        borderColor: `color-mix(in srgb, ${tone} 40%, transparent)`,
        backgroundColor: `color-mix(in srgb, ${tone} 10%, transparent)`,
      }}
    >
      <span className="relative flex h-2 w-2">
        {(linked || linking) && (
          <span className="absolute inline-flex h-full w-full rounded-full opacity-60 motion-safe:animate-ping" style={{ backgroundColor: tone }} />
        )}
        <span className="relative inline-flex h-2 w-2 rounded-full" style={{ backgroundColor: tone }} />
      </span>
      {label}
    </span>
  );
}

function LinkedAccount({ status, onRevoke }: { status: LinkState; onRevoke: () => Promise<void> }) {
  const [confirming, setConfirming] = useState(false);
  const [revoking, setRevoking] = useState(false);

  const revoke = async () => {
    setRevoking(true);
    await onRevoke();
    setRevoking(false);
    setConfirming(false);
  };

  return (
    <div className="rounded-lg border border-[var(--color-border-subtle)] bg-[var(--color-panel)]">
      <div className="flex flex-wrap items-center gap-4 p-4 sm:p-5">
        <span className="flex h-11 w-11 shrink-0 items-center justify-center rounded-full bg-[color-mix(in_srgb,var(--color-accent)_16%,transparent)] text-[var(--color-accent)]">
          <TelegramGlyph className="h-5 w-5" />
        </span>
        <div className="min-w-0 flex-1">
          <p className="text-sm font-medium text-[var(--color-text-primary)]">
            Chat <span className="mono">{status.chatIdMasked ?? '—'}</span>
          </p>
          <p className="mt-0.5 text-sm text-[var(--color-text-muted)]">
            {status.linkedAt ? `Liên kết từ ${formatDate(status.linkedAt)}` : 'Đã liên kết'}
          </p>
        </div>
        {!confirming && (
          <button
            type="button"
            onClick={() => setConfirming(true)}
            className="rounded-md border border-[var(--color-border-strong)] px-3 py-1.5 text-sm text-[var(--color-text-secondary)] hover:border-[var(--color-down)] hover:text-[var(--color-down)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)]"
          >
            Huỷ liên kết
          </button>
        )}
      </div>
      {confirming && (
        <div className="flex flex-wrap items-center justify-between gap-3 border-t border-[var(--color-border-subtle)] bg-[color-mix(in_srgb,var(--color-down)_7%,transparent)] px-4 py-3 sm:px-5">
          <p className="text-sm text-[var(--color-text-secondary)]">
            Bot sẽ ngừng nhắn cho bạn cho đến khi bạn liên kết lại.
          </p>
          <div className="flex gap-2">
            <button
              type="button"
              onClick={() => setConfirming(false)}
              disabled={revoking}
              className="rounded-md px-3 py-1.5 text-sm text-[var(--color-text-secondary)] hover:bg-[var(--color-surface-hover)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)]"
            >
              Giữ liên kết
            </button>
            <button
              type="button"
              onClick={revoke}
              disabled={revoking}
              className="rounded-md bg-[var(--color-down)] px-3 py-1.5 text-sm font-medium text-white hover:opacity-90 disabled:cursor-not-allowed disabled:opacity-60 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)]"
            >
              {revoking ? 'Đang huỷ…' : 'Huỷ liên kết'}
            </button>
          </div>
        </div>
      )}
    </div>
  );
}

function LinkSteps({
  linking,
  deepLink,
  onStart,
  onCancel,
}: {
  linking: boolean;
  deepLink: string | null;
  onStart: () => void;
  onCancel: () => void;
}) {
  // The three steps are a real sequence, so they are numbered. While a link is
  // in flight, step 1 is done and step 2 is the one the user owes us.
  const current = linking ? 1 : 0;
  const steps = [
    'Mở bot trong Telegram bằng nút bên dưới.',
    'Bấm Start trong cuộc trò chuyện với bot.',
    'Quay lại trang này. Trạng thái tự cập nhật sau vài giây.',
  ];
  return (
    <div className="rounded-lg border border-[var(--color-border-subtle)] bg-[var(--color-panel)] p-4 sm:p-5">
      <ol className="space-y-3">
        {steps.map((text, i) => {
          const done = i < current;
          const active = i === current;
          return (
            <li key={text} className="flex items-start gap-3 text-sm">
              <span
                className={`mt-px flex h-6 w-6 shrink-0 items-center justify-center rounded-full border text-xs font-semibold ${
                  done
                    ? 'border-[var(--color-up)] bg-[var(--color-up)] text-white'
                    : active
                      ? 'border-[var(--color-accent)] text-[var(--color-accent)]'
                      : 'border-[var(--color-border-strong)] text-[var(--color-text-dim)]'
                }`}
              >
                {done ? '✓' : i + 1}
              </span>
              <span
                className={`pt-0.5 leading-relaxed ${
                  active ? 'text-[var(--color-text-primary)]' : 'text-[var(--color-text-muted)]'
                }`}
              >
                {text}
              </span>
            </li>
          );
        })}
      </ol>
      <div className="mt-5 flex flex-wrap items-center gap-3">
        {!linking ? (
          <button
            type="button"
            onClick={onStart}
            className="inline-flex items-center gap-2 rounded-md bg-[var(--color-accent)] px-4 py-2 text-sm font-medium text-white hover:bg-[var(--color-accent-hover)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] focus-visible:ring-offset-2 focus-visible:ring-offset-[var(--color-page)]"
          >
            <TelegramGlyph className="h-4 w-4" />
            Mở Telegram để liên kết
          </button>
        ) : (
          <>
            <span className="inline-flex items-center gap-2 text-sm text-[var(--color-text-secondary)]" aria-live="polite">
              <span className="h-3.5 w-3.5 rounded-full border-2 border-[var(--color-border-strong)] border-t-[var(--color-accent)] motion-safe:animate-spin" />
              Đang chờ bạn bấm Start…
            </span>
            {deepLink && (
              <a
                href={deepLink}
                target="_blank"
                rel="noopener noreferrer"
                className="rounded-md border border-[var(--color-border-strong)] px-3 py-1.5 text-sm text-[var(--color-text-secondary)] hover:text-[var(--color-text-primary)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)]"
              >
                Mở lại Telegram
              </a>
            )}
            <button
              type="button"
              onClick={onCancel}
              className="rounded-md px-3 py-1.5 text-sm text-[var(--color-text-muted)] hover:text-[var(--color-text-primary)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)]"
            >
              Huỷ
            </button>
          </>
        )}
      </div>
      {linking && (
        <p className="mt-3 text-xs text-[var(--color-text-dim)]">
          Liên kết hết hạn sau 10 phút. Nếu hết hạn, bấm Huỷ rồi thử lại.
        </p>
      )}
    </div>
  );
}

function WatchlistDirections({
  rows,
  savingSymbol,
  activeSymbol,
  onFocusRow,
  onChange,
}: {
  rows: WatchlistRow[];
  savingSymbol: string | null;
  activeSymbol: string | null;
  onFocusRow: (symbol: string) => void;
  onChange: (symbol: string, direction: WatchlistDirection) => void;
}) {
  return (
    <ul className="divide-y divide-[var(--color-border-subtle)] overflow-hidden rounded-lg border border-[var(--color-border-subtle)] bg-[var(--color-panel)]">
      {rows.map((row) => {
        const { base, quote } = splitSymbol(row.symbol);
        const active = row.symbol === activeSymbol;
        return (
          <li
            key={row.symbol}
            onMouseEnter={() => onFocusRow(row.symbol)}
            onFocus={() => onFocusRow(row.symbol)}
            className={`flex flex-wrap items-center justify-between gap-3 px-4 py-3 transition-colors sm:px-5 ${
              active ? 'bg-[var(--color-row-sel)]' : 'hover:bg-[var(--color-row-hover)]'
            }`}
          >
            <div className="flex min-w-0 items-baseline gap-2">
              <span className="text-[0.9375rem] font-semibold text-[var(--color-text-primary)]">{base}</span>
              {quote && <span className="text-sm text-[var(--color-text-dim)]">/{quote}</span>}
              {savingSymbol === row.symbol && (
                <span className="ml-1 text-xs text-[var(--color-text-dim)]" aria-live="polite">
                  Đang lưu…
                </span>
              )}
            </div>
            <DirectionSegments
              symbol={row.symbol}
              value={row.telegramDirection}
              disabled={savingSymbol === row.symbol}
              onChange={(next) => onChange(row.symbol, next)}
            />
          </li>
        );
      })}
    </ul>
  );
}

function DirectionSegments({
  symbol,
  value,
  disabled,
  onChange,
}: {
  symbol: string;
  value: WatchlistDirection;
  disabled: boolean;
  onChange: (next: WatchlistDirection) => void;
}) {
  return (
    <fieldset
      disabled={disabled}
      className="inline-flex rounded-md border border-[var(--color-border-strong)] bg-[var(--color-surface)] p-0.5"
    >
      <legend className="sr-only">Hướng cảnh báo cho {symbol}</legend>
      {DIRECTION_OPTIONS.map((opt) => {
        const checked = value === opt.value;
        const tone =
          opt.value === 'UP_ONLY'
            ? 'var(--color-up)'
            : opt.value === 'DOWN_ONLY'
              ? 'var(--color-down)'
              : 'var(--color-text-primary)';
        return (
          <label
            key={opt.value}
            className="relative cursor-pointer rounded px-2.5 py-1 text-[0.8125rem] font-medium transition-colors has-[:focus-visible]:ring-2 has-[:focus-visible]:ring-[var(--color-accent)]"
            style={
              checked
                ? { color: tone, backgroundColor: 'var(--color-surface-hover)' }
                : { color: 'var(--color-text-muted)' }
            }
          >
            <input
              type="radio"
              name={`direction-${symbol}`}
              value={opt.value}
              checked={checked}
              onChange={() => onChange(opt.value)}
              className="sr-only"
            />
            {opt.label}
          </label>
        );
      })}
    </fieldset>
  );
}

function EmptyWatchlist() {
  return (
    <div className="rounded-lg border border-dashed border-[var(--color-border-strong)] px-5 py-8 text-center">
      <p className="text-sm font-medium text-[var(--color-text-primary)]">Watchlist đang trống</p>
      <p className="mx-auto mt-1 max-w-sm text-sm text-[var(--color-text-muted)]">
        Bạn chưa nhận cảnh báo nào vì chưa theo dõi cặp nào. Thêm cặp từ bảng scanner, rồi chọn hướng ở đây.
      </p>
      <Link
        href="/"
        className="mt-4 inline-block rounded-md border border-[var(--color-border-strong)] px-3 py-1.5 text-sm text-[var(--color-text-secondary)] hover:text-[var(--color-text-primary)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)]"
      >
        Mở scanner
      </Link>
    </div>
  );
}

/**
 * A replica of the message the bot sends, laid out like a Telegram chat
 * bubble. Values the page cannot know (price, 24h change) are shown as
 * placeholders rather than invented numbers.
 */
function AlertPreview({ row }: { row: WatchlistRow | null }) {
  const [timeframe, setTimeframe] = useState<AlertTimeframe>('4h');
  const symbol = row?.symbol ?? 'BTCUSDT';
  const up = row?.telegramDirection !== 'DOWN_ONLY';
  const { cross, confirm } = useMemo(() => sampleCandles(timeframe), [timeframe]);
  const tf = timeframe.toUpperCase();

  return (
    <div>
      <div className="mb-3 flex items-baseline justify-between gap-3">
        <h2 id="tg-preview" className="text-base font-semibold text-[var(--color-text-primary)]">
          Tin nhắn bạn sẽ nhận
        </h2>
        <div role="group" aria-label="Khung thời gian mẫu" className="flex gap-1">
          {ALERT_TIMEFRAMES.map((t) => (
            <button
              key={t}
              type="button"
              aria-pressed={t === timeframe}
              onClick={() => setTimeframe(t)}
              className={`rounded px-1.5 py-0.5 text-xs font-medium focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] ${
                t === timeframe
                  ? 'bg-[var(--color-surface-hover)] text-[var(--color-text-primary)]'
                  : 'text-[var(--color-text-dim)] hover:text-[var(--color-text-secondary)]'
              }`}
            >
              {t.toUpperCase()}
            </button>
          ))}
        </div>
      </div>

      <div className="rounded-xl border border-[var(--color-border-subtle)] bg-[var(--color-surface)] p-3">
        <div className="mb-3 flex items-center gap-2.5 border-b border-[var(--color-border-subtle)] pb-3">
          <span className="flex h-8 w-8 items-center justify-center rounded-full bg-[var(--color-accent)] text-white">
            <TelegramGlyph className="h-4 w-4" />
          </span>
          <div className="leading-tight">
            <p className="text-sm font-medium text-[var(--color-text-primary)]">Trade-for-Life</p>
            <p className="text-xs text-[var(--color-text-dim)]">bot</p>
          </div>
        </div>

        <div className="mr-4 rounded-2xl rounded-tl-md bg-[color-mix(in_srgb,var(--color-accent)_12%,var(--color-surface-raised))] px-3.5 py-3 text-[0.8125rem] leading-[1.55] text-[var(--color-text-primary)]">
          <p className="font-semibold">🔔 CẢNH BÁO EMA 7×25 — KHUNG {tf}</p>
          <p className="mt-2">
            Cặp: <span className="font-semibold">{symbol}</span>
          </p>
          <p>
            Giá (nến xác nhận): <Placeholder>giá đóng nến</Placeholder>
          </p>
          <p>
            24h: <Placeholder>% thay đổi</Placeholder>
          </p>
          <p>
            Xu hướng:{' '}
            <span className="font-semibold" style={{ color: up ? 'var(--color-up)' : 'var(--color-down)' }}>
              {up ? 'TĂNG' : 'GIẢM'}
            </span>
          </p>
          <p>Đã có nến xác nhận ở khung {tf}</p>
          <p className="mt-2">Nến cross: {cross}</p>
          <p>Nến xác nhận: {confirm}</p>
          <p className="break-all">
            Chart Binance:{' '}
            <span className="text-[var(--color-accent)]">
              binance.com/vi/trade/{symbol.replace(/USDT$/, '_USDT')}
            </span>
          </p>
          <p className="mt-1 text-right text-[0.6875rem] text-[var(--color-text-dim)]">{confirm.slice(-9, -4)}</p>
        </div>
      </div>

      <p className="mt-3 text-xs leading-relaxed text-[var(--color-text-dim)]">
        {row
          ? row.telegramDirection === 'BOTH'
            ? `Mẫu cho ${symbol}. Cặp này nhận cả tín hiệu tăng và giảm.`
            : `Mẫu cho ${symbol}. Cặp này chỉ nhận tín hiệu ${up ? 'tăng' : 'giảm'}.`
          : 'Mẫu minh hoạ. Thêm cặp vào watchlist để nhận tin nhắn như thế này.'}
      </p>
    </div>
  );
}

function Placeholder({ children }: { children: React.ReactNode }) {
  return (
    <span className="rounded bg-[var(--color-surface-hover)] px-1 text-[var(--color-text-muted)]">
      {children}
    </span>
  );
}

function Skeleton({ className = '' }: { className?: string }) {
  return (
    <div
      aria-hidden="true"
      className={`rounded-lg bg-[var(--color-surface-raised)] motion-safe:animate-pulse ${className}`}
    />
  );
}

function TelegramGlyph({ className }: { className?: string }) {
  return (
    <svg aria-hidden="true" viewBox="0 0 24 24" className={className} fill="currentColor">
      <path d="M21.4 4.3 18.3 19c-.2 1-.8 1.3-1.7.8l-4.6-3.4-2.2 2.1c-.3.3-.5.5-1 .5l.3-4.7 8.6-7.8c.4-.3-.1-.5-.6-.2L6.5 13 2 11.6c-1-.3-1-1 .2-1.5L20.1 3.2c.8-.3 1.6.2 1.3 1.1Z" />
    </svg>
  );
}

function splitSymbol(symbol: string): { base: string; quote: string | null } {
  return symbol.endsWith('USDT') && symbol.length > 4
    ? { base: symbol.slice(0, -4), quote: 'USDT' }
    : { base: symbol, quote: null };
}

/**
 * The two most recent closed candles for a frame, formatted like the bot
 * (dd/MM/yyyy HH:mm ICT). Binance candles open on UTC boundaries, so
 * flooring epoch millis by the frame length lines up for 1h, 4h and 1d.
 */
function sampleCandles(timeframe: AlertTimeframe): { cross: string; confirm: string } {
  const step = TIMEFRAME_MS[timeframe];
  const confirmOpen = Math.floor(Date.now() / step) * step - step;
  return { cross: formatICT(confirmOpen - step), confirm: formatICT(confirmOpen) };
}

const ictFormatter = new Intl.DateTimeFormat('en-GB', {
  timeZone: 'Asia/Ho_Chi_Minh',
  day: '2-digit',
  month: '2-digit',
  year: 'numeric',
  hour: '2-digit',
  minute: '2-digit',
  hour12: false,
});

function formatICT(ms: number): string {
  const parts = Object.fromEntries(ictFormatter.formatToParts(ms).map((p) => [p.type, p.value]));
  return `${parts.day}/${parts.month}/${parts.year} ${parts.hour}:${parts.minute} ICT`;
}

function formatDate(iso: string): string {
  return new Date(iso).toLocaleDateString('vi-VN', { day: '2-digit', month: '2-digit', year: 'numeric' });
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
