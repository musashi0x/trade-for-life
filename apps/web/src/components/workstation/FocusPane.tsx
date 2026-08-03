'use client';

import type { ScanResult, ScannerSettings, Timeframe } from '@/types';
import { TIMEFRAMES, compareTimeframes } from '@/lib/timeframes';
import { binanceUrl, tradingViewUrl } from '@/lib/scanner/results';
import {
  ageColor,
  formatAge,
  formatChange,
  formatPrice,
} from '@/lib/ui/format';
import {
  buildVerdict,
  confirmationTag,
  primaryAnalysis,
  rowDirectionColor,
  stateColor,
  stateLabel,
} from '@/lib/ui/ladder';
import { RibbonSpark } from './RibbonSpark';
import { TimeframeLadder } from './TimeframeLadder';

/**
 * Right column: answers “is this real?” for the focused symbol without leaving
 * the workstation — ribbon snapshot, agreement ladder, verdict, and chart links.
 */
export function FocusPane({
  row,
  settings,
  watched,
  onToggleWatch,
  pendingSymbol = null,
}: {
  row: ScanResult | null;
  settings: ScannerSettings;
  watched: boolean;
  onToggleWatch: (symbol: string) => void;
  /** Symbol selected (e.g. from an alert) before the engine has a known row for it. */
  pendingSymbol?: string | null;
}) {
  if (!row) {
    return (
      <aside className="flex h-full min-h-0 flex-col border-l border-[var(--color-border-subtle)] bg-[var(--color-panel)]">
        <div className="flex flex-1 items-center justify-center px-6 text-center text-[12px] leading-relaxed text-[var(--color-text-faint)]">
          {pendingSymbol ? (
            <>
              Waiting for scan data on{' '}
              <span className="mono text-[var(--color-text-muted)]">{pendingSymbol}</span>. It will
              appear here after the next cycle classifies it.
            </>
          ) : (
            <>Select a row or focus an alert to inspect timeframe agreement and ribbon state.</>
          )}
        </div>
      </aside>
    );
  }

  const tag = confirmationTag(row.mtf);
  const dirColor = rowDirectionColor(row);
  const analysis = primaryAnalysis(row, settings.anchorTimeframe);
  const verdict = buildVerdict(row, settings);
  const primaryTf: Timeframe =
    row.mtf?.timeframes[0] ?? row.formingTimeframes[0] ?? settings.anchorTimeframe;

  // Which frame the ribbon snapshot is actually drawn from. Mirrors `primaryAnalysis` so
  // the caption cannot name one timeframe while the chart shows another.
  const ribbonTf =
    row.formingTimeframes.find((tf) => row.analyses[tf]) ??
    (row.analyses[settings.anchorTimeframe] ? settings.anchorTimeframe : null);

  const age =
    row.mtf?.freshestCandlesSinceAlignment ?? row.freshestCandlesSinceAlignment ?? null;
  const spreadPct =
    analysis && Number.isFinite(analysis.emaDistance)
      ? (analysis.emaDistance * 100).toFixed(2)
      : null;

  return (
    <aside className="flex h-full min-h-0 flex-col border-l border-[var(--color-border-subtle)] bg-[var(--color-panel)]">
      <header className="shrink-0 border-b border-[var(--color-border-subtle)] px-4 py-3">
        <div className="flex items-start gap-3">
          <div className="min-w-0 flex-1">
            <div className="flex items-baseline gap-2">
              <h2 className="mono text-lg font-semibold tracking-tight">{row.baseAsset}</h2>
              <span className="text-[11px] text-[var(--color-text-faint)]">{row.quoteAsset}</span>
            </div>
            <div className="mt-1 flex flex-wrap items-baseline gap-2">
              <span className="mono text-[15px] font-semibold tabular">
                {formatPrice(row.lastPrice)}
              </span>
              <span
                className="mono text-[12px] tabular"
                style={{
                  color:
                    row.priceChangePercent24h >= 0
                      ? 'var(--color-up)'
                      : 'var(--color-down)',
                }}
              >
                {formatChange(row.priceChangePercent24h)}
              </span>
              <span
                className="rounded border px-1.5 py-0.5 text-[10px] font-semibold mono"
                style={{ color: tag.color, borderColor: tag.color }}
              >
                {tag.label}
              </span>
            </div>
          </div>
        </div>

        <div className="mt-3">
          <TimeframeLadder analyses={row.analyses} anchor={settings.anchorTimeframe} />
        </div>

        <p className="mt-2 mono text-[10.5px] text-[var(--color-text-faint)]">
          {age !== null && (
            <>
              aligned {formatAge(age)} ago
              {spreadPct !== null && <> · ribbon spread {spreadPct}%</>}
            </>
          )}
          {age === null && 'no forming alignment on scanned frames'}
        </p>
      </header>

      <div className="min-h-0 flex-1 overflow-y-auto">
        <div className="border-b border-[var(--color-border-subtle)] px-4 py-3">
          <div className="mb-2 flex items-center justify-between">
            <span className="text-[9px] font-semibold tracking-[0.1em] text-[var(--color-text-dim)]">
              RIBBON
            </span>
            <span className="mono text-[10px] text-[var(--color-text-faint)]">
              {ribbonTf ?? '—'} · spread {spreadPct !== null ? `${spreadPct}%` : '—'}
            </span>
          </div>
          <div className="flex justify-center rounded border border-[var(--color-hairline)] bg-[var(--color-surface)] px-2 py-3">
            <RibbonSpark
              emaValues={analysis?.emaValues ?? []}
              lastClose={analysis?.lastClose ?? row.lastPrice}
              color={dirColor}
              periods={settings.emaPeriods}
              showLabels
              width={280}
              height={104}
            />
          </div>
          <p className="mt-2 text-[10px] leading-relaxed text-[var(--color-text-faint)]">
            Current EMA levels by period (not a historical series). A clean fan is aligned; an
            amber segment is a crossing, so the ribbon is tangled on this frame. The dashed rule
            is the last close, pinned to the edge with an arrow when it sits outside the ribbon.
          </p>
        </div>

        <div className="px-4 py-3">
          <h3 className="mb-2 text-[9px] font-semibold tracking-[0.1em] text-[var(--color-text-dim)]">
            TIMEFRAME AGREEMENT
          </h3>
          <ul className="flex flex-col gap-1">
            {TIMEFRAMES.map((tf) => {
              const a = row.analyses[tf];
              const atOrAbove = compareTimeframes(tf, settings.anchorTimeframe) >= 0;
              const candles = a?.alignment.candlesSinceAlignment;
              const saturated = a?.alignment.saturated ?? false;
              const spread =
                a && !a.insufficientHistory
                  ? `${(a.emaDistance * 100).toFixed(2)}%`
                  : '—';

              return (
                <li
                  key={tf}
                  className="grid grid-cols-[36px_1fr_52px_40px] items-center gap-2 rounded px-1 py-1 hover:bg-[var(--color-row-hover)]"
                >
                  <span
                    className="mono text-[11px] font-semibold"
                    style={{
                      color: atOrAbove
                        ? 'var(--color-text-strong)'
                        : 'var(--color-text-ghost)',
                    }}
                  >
                    {tf}
                  </span>
                  <span className="truncate text-[11px]" style={{ color: stateColor(a) }}>
                    {stateLabel(a)}
                  </span>
                  <span
                    className="mono text-right text-[10.5px]"
                    style={{
                      color: a?.inTouchBand
                        ? 'var(--color-warn)'
                        : 'var(--color-text-dim)',
                    }}
                  >
                    {spread}
                  </span>
                  <span
                    className="mono text-right text-[10.5px]"
                    style={{ color: ageColor(candles) }}
                  >
                    {a && !a.insufficientHistory
                      ? formatAge(candles, saturated)
                      : '—'}
                  </span>
                </li>
              );
            })}
          </ul>

          <p className="mt-3 text-[10.5px] leading-relaxed text-[var(--color-text-faint)]">
            {verdict}
          </p>
        </div>
      </div>

      <footer className="flex shrink-0 gap-2 border-t border-[var(--color-border-subtle)] px-3 py-2.5">
        <button
          type="button"
          onClick={() => onToggleWatch(row.symbol)}
          className={[
            'flex-1 rounded border py-1.5 text-[11px] font-semibold',
            watched
              ? 'border-[var(--color-warn-border)] bg-[var(--color-warn-bg)] text-[var(--color-warn)]'
              : 'border-[var(--color-border-focus)] bg-[var(--color-surface-hover)] text-[var(--color-text-primary)]',
          ].join(' ')}
        >
          {watched ? '★ Watching' : '☆ Watch'}
        </button>
        <a
          href={tradingViewUrl(row.symbol, primaryTf)}
          target="_blank"
          rel="noopener noreferrer"
          className="flex-1 rounded border border-[var(--color-border-subtle)] py-1.5 text-center text-[11px] text-[var(--color-text-secondary)] hover:bg-[var(--color-surface-hover)] hover:text-[var(--color-text-primary)]"
        >
          TradingView ↗
        </a>
        <a
          href={binanceUrl(row.baseAsset, row.quoteAsset)}
          target="_blank"
          rel="noopener noreferrer"
          className="flex-1 rounded border border-[var(--color-border-subtle)] py-1.5 text-center text-[11px] text-[var(--color-text-secondary)] hover:bg-[var(--color-surface-hover)] hover:text-[var(--color-text-primary)]"
        >
          Binance ↗
        </a>
      </footer>
    </aside>
  );
}
