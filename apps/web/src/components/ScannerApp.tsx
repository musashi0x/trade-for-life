'use client';

import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { usePaneWidth } from '@/hooks/usePaneWidth';
import { useScanner } from '@/hooks/useScanner';
import { FOCUS_PANE, TRIAGE_PANE } from '@/lib/layout';
import { AccountBar } from './AccountBar';
import { MigrationPrompt } from './MigrationPrompt';
import { StatusBar } from './StatusBar';
import { ThemeToggle } from './ThemeToggle';
import { FocusPane } from './workstation/FocusPane';
import { ResultList } from './workstation/ResultList';
import { SettingsModal } from './workstation/SettingsModal';
import { TriagePanel } from './workstation/TriagePanel';

/**
 * Workstation shell (design direction 1B): triage · list · focus.
 *
 * Data sources (all live via `useScanner`):
 * - Forming list → client ScanEngine → MarketDataClient (`/v1/universe`, `/v1/klines`)
 * - Known catalog → same engine (watchlist / focus when not forming)
 * - Alerts → client alert engine on sweep + watchlist stream closes
 * - Watchlist / settings → accountStore (localStorage or Clerk-backed API)
 * - Status weight / degraded → `/v1/status`
 * - Server scan freshness (optional) → `/v1/scan` when NEXT_PUBLIC_SERVER_SCAN=true
 */
export function ScannerApp() {
  const scanner = useScanner();
  const { start } = scanner;

  // One ref for the grid, shared by both pane hooks so they measure the same box and each
  // knows how much room the other has taken.
  const gridRef = useRef<HTMLDivElement | null>(null);
  const triagePane = usePaneWidth({
    pane: TRIAGE_PANE,
    sibling: FOCUS_PANE,
    containerRef: gridRef,
  });
  const focusPane = usePaneWidth({
    pane: FOCUS_PANE,
    sibling: TRIAGE_PANE,
    containerRef: gridRef,
  });

  /** Explicit user/alert selection. When null, fall back to the freshest forming row. */
  const [selectedSymbol, setSelectedSymbol] = useState<string | null>(null);
  const [settingsOpen, setSettingsOpen] = useState(false);

  useEffect(() => {
    start();
  }, [start]);

  const freshestForming = useMemo(() => {
    if (scanner.results.length === 0) return null;
    return [...scanner.results].sort((a, b) => {
      const aSince = a.freshestCandlesSinceAlignment ?? Number.MAX_SAFE_INTEGER;
      const bSince = b.freshestCandlesSinceAlignment ?? Number.MAX_SAFE_INTEGER;
      if (aSince !== bSince) return aSince - bSince;
      return b.quoteVolume24h - a.quoteVolume24h;
    })[0]!.symbol;
  }, [scanner.results]);

  // Prefer explicit selection; otherwise show the freshest forming row so focus is not blank.
  const activeSymbol = selectedSymbol ?? freshestForming;

  // Prefer forming results, fall back to last-known catalog (alert focus, watchlist).
  const selectedRow = useMemo(() => {
    if (!activeSymbol) return null;
    return (
      scanner.results.find((r) => r.symbol === activeSymbol) ??
      scanner.knownResults.find((r) => r.symbol === activeSymbol) ??
      null
    );
  }, [scanner.results, scanner.knownResults, activeSymbol]);

  const focusSymbol = useCallback((symbol: string) => {
    setSelectedSymbol(symbol.trim().toUpperCase());
  }, []);

  // Keyboard: J/K move selection among current forming results, W toggles watch, S settings.
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      const target = e.target as HTMLElement | null;
      if (
        target &&
        (target.tagName === 'INPUT' ||
          target.tagName === 'TEXTAREA' ||
          target.tagName === 'SELECT' ||
          target.isContentEditable ||
          // A dropdown built from buttons instead of a native <select> has no tag name to
          // match on, and it consumes letters itself for typeahead — without this, picking
          // "DOWN" by keyboard would also toggle Settings on the way past 's'.
          target.closest('[role="combobox"], [role="listbox"]'))
      ) {
        return;
      }

      if (e.key === ',' && (e.metaKey || e.ctrlKey)) {
        e.preventDefault();
        setSettingsOpen(true);
        return;
      }

      if ((e.key === 's' || e.key === 'S') && !e.metaKey && !e.ctrlKey) {
        setSettingsOpen((v) => !v);
        return;
      }

      if (e.key === 'w' || e.key === 'W') {
        if (activeSymbol) scanner.toggleWatch(activeSymbol);
        return;
      }

      if (e.key !== 'j' && e.key !== 'J' && e.key !== 'k' && e.key !== 'K') return;
      if (scanner.results.length === 0) return;

      const sorted = [...scanner.results].sort((a, b) => {
        const aSince = a.freshestCandlesSinceAlignment ?? Number.MAX_SAFE_INTEGER;
        const bSince = b.freshestCandlesSinceAlignment ?? Number.MAX_SAFE_INTEGER;
        if (aSince !== bSince) return aSince - bSince;
        return b.quoteVolume24h - a.quoteVolume24h;
      });

      const idx = activeSymbol ? sorted.findIndex((r) => r.symbol === activeSymbol) : -1;
      const delta = e.key === 'j' || e.key === 'J' ? 1 : -1;
      const next = sorted[(idx + delta + sorted.length) % sorted.length];
      if (next) setSelectedSymbol(next.symbol);
    };

    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, [scanner, activeSymbol]);

  const progressNote = useMemo(() => {
    const p = scanner.progress;
    const confirmed = scanner.results.filter((r) => r.mtf).length;
    const forming = scanner.results.length - confirmed;
    const parts = [`${confirmed} confirmed`, `${forming} forming`];
    if (p.lastCompletedAt !== null) {
      parts.push(`${p.excludedNotForming} not forming`);
      parts.push(`${p.excludedInsufficientHistory} short history`);
    }
    return parts.join(' · ');
  }, [scanner.progress, scanner.results]);

  /**
   * First sweep, nothing classified yet. `lastCompletedAt` rather than the phase: the
   * engine sits at `idle` between the mount and the first cycle, and a blank "no pairs
   * match" in that gap reads as a finished scan that found nothing.
   */
  const paused = scanner.progress.phase === 'paused';

  // Paused before the first cycle is a deliberate stop, not a wait — a skeleton that
  // shimmers until the user hits Resume would be lying about work in flight.
  const initialLoading =
    !paused && scanner.progress.lastCompletedAt === null && scanner.results.length === 0;
  const apiOnline = scanner.api !== null;
  const weight = scanner.api?.upstream?.budget;

  return (
    <div className="flex h-full min-h-0 flex-1 flex-col overflow-hidden bg-[var(--color-page)]">
      <header className="flex shrink-0 flex-wrap items-center gap-x-3 gap-y-2 border-b border-[var(--color-border-subtle)] bg-[var(--color-panel)] px-3 py-2">
        <div className="flex items-baseline gap-2">
          <h1 className="text-[13px] font-semibold tracking-[0.04em]">EMA TREND SCANNER</h1>
          <span className="mono text-[10px] text-[var(--color-text-faint)]">
            {scanner.settings.emaPeriods.join('·')} · anchor {scanner.settings.anchorTimeframe} ·
            confirm {scanner.settings.minAlignedTimeframes}+
          </span>
        </div>

        {scanner.settings.muted && (
          <span className="rounded border border-[var(--color-warn-border)] bg-[var(--color-warn-bg)] px-1.5 py-0.5 text-[10px] text-[var(--color-warn)]">
            MUTED
          </span>
        )}

        {!apiOnline && scanner.progress.phase !== 'idle' && (
          <span className="rounded border border-[var(--color-warn-border)] bg-[var(--color-warn-bg)] px-1.5 py-0.5 text-[10px] text-[var(--color-warn)]">
            API not connected
          </span>
        )}

        {weight && (
          <span className="hidden mono text-[10px] text-[var(--color-text-faint)] md:inline">
            weight {weight.usedWeight}/{weight.ceiling}
          </span>
        )}

        <span className="hidden text-[10px] text-[var(--color-text-faint)] lg:inline">
          J/K row · W watch · S settings
        </span>

        <div className="ml-auto flex flex-wrap items-center gap-2">
          <button
            type="button"
            onClick={paused ? scanner.resume : scanner.pause}
            className="rounded border border-[var(--color-border-subtle)] px-2 py-1 text-[11px] text-[var(--color-text-muted)] hover:bg-[var(--color-surface-hover)] hover:text-[var(--color-text-primary)]"
          >
            {paused ? 'Resume' : 'Pause'}
          </button>
          <button
            type="button"
            onClick={() => setSettingsOpen(true)}
            className="rounded border border-[var(--color-border-subtle)] px-2 py-1 text-[11px] text-[var(--color-text-muted)] hover:bg-[var(--color-surface-hover)] hover:text-[var(--color-text-primary)]"
          >
            Settings
          </button>
          <ThemeToggle />
          <AccountBar />
        </div>
      </header>

      <div className="shrink-0 border-b border-[var(--color-border-subtle)]">
        <StatusBar
          progress={scanner.progress}
          universeSize={scanner.universeSize}
          api={scanner.api}
          serverScan={scanner.serverScan}
          connection={scanner.connection}
          errorCount={scanner.errors.length}
          onPause={scanner.pause}
          onResume={scanner.resume}
        />
      </div>

      <div className="shrink-0 px-3 pt-2">
        <MigrationPrompt
          mode={scanner.storage.mode}
          accountEmpty={scanner.storage.accountEmpty}
          loading={scanner.storage.loading}
        />
      </div>

      {scanner.banner && (
        <div
          role="status"
          className={[
            'mx-3 mt-2 flex shrink-0 items-center gap-3 rounded border px-3 py-2 text-sm',
            scanner.banner.kind === 'error'
              ? 'border-[var(--color-down)] text-[var(--color-down)]'
              : scanner.banner.kind === 'warn'
                ? 'border-[var(--color-warn)] text-[var(--color-warn)]'
                : 'border-[var(--color-border-subtle)] text-[var(--color-text-muted)]',
          ].join(' ')}
        >
          <span>{scanner.banner.message}</span>
          <button
            type="button"
            onClick={scanner.dismissBanner}
            className="ml-auto text-xs opacity-70 hover:opacity-100"
          >
            Dismiss
          </button>
        </div>
      )}

      {/*
        One constrained grid row: minmax(0,1fr) so columns share the remaining viewport
        height and scroll inside, instead of growing the document past the footer.

        Both side tracks are plain `var()`s with fallbacks rather than `minmax()`: the resize
        handles own those widths, and the fallbacks are what the server renders before
        usePaneWidth restores the stored values.
      */}
      <div
        ref={gridRef}
        className="grid min-h-0 flex-1 grid-cols-1 grid-rows-[minmax(0,1fr)] overflow-hidden lg:grid-cols-[var(--triage-width,300px)_minmax(0,1fr)_var(--focus-width,460px)]"
      >
        <div className="relative min-h-0 overflow-hidden max-lg:max-h-[32vh] lg:max-h-none">
          <TriagePanel
            alerts={scanner.alerts}
            watchlist={scanner.watchlist}
            onFocus={focusSymbol}
            onToggleWatch={scanner.toggleWatch}
            onClear={scanner.clearAlerts}
          />
          <div
            {...triagePane.separatorProps}
            className="group absolute inset-y-0 right-0 z-10 hidden w-[9px] cursor-col-resize touch-none select-none focus:outline-none lg:block"
          >
            <div className="ml-auto h-full w-px bg-transparent transition-colors group-hover:bg-[var(--color-border-focus)] group-focus-visible:bg-[var(--color-accent)]" />
          </div>
        </div>
        <div className="min-h-0 overflow-hidden">
          <ResultList
            results={scanner.results}
            knownResults={scanner.knownResults}
            watchlist={scanner.watchlist}
            watchlistExpiries={scanner.watchlistExpiries}
            emptiedByExpiry={scanner.storage.emptiedByExpiry}
            settings={scanner.settings}
            selectedSymbol={activeSymbol}
            onSelect={focusSymbol}
            onToggleWatch={scanner.toggleWatch}
            onKeepWatch={scanner.keepWatch}
            peekCandles={scanner.peekCandles}
            progressNote={progressNote}
            loading={initialLoading}
          />
        </div>
        <div className="relative min-h-0 overflow-hidden max-lg:max-h-[40vh] lg:max-h-none">
          {/*
            Both separators are hidden below `lg`, where the layout stacks and there is no
            horizontal split to drag. The hit area is 9px but the visible line is 1px, sitting
            on the pane's own border. It stays fully inside the column — the grid clips
            overflow, so a handle straddling the border would lose half its target area.
          */}
          <div
            {...focusPane.separatorProps}
            className="group absolute inset-y-0 left-0 z-10 hidden w-[9px] cursor-col-resize touch-none select-none focus:outline-none lg:block"
          >
            <div className="h-full w-px bg-transparent transition-colors group-hover:bg-[var(--color-border-focus)] group-focus-visible:bg-[var(--color-accent)]" />
          </div>
          <FocusPane
            row={selectedRow}
            settings={scanner.settings}
            watched={activeSymbol !== null && scanner.watchlist.includes(activeSymbol)}
            onToggleWatch={scanner.toggleWatch}
            pendingSymbol={selectedRow ? null : activeSymbol}
            loadCandles={scanner.loadCandles}
            loading={initialLoading}
          />
        </div>
      </div>

      <footer className="shrink-0 border-t border-[var(--color-border-subtle)] bg-[var(--color-page)] px-3 py-1.5 text-[10px] text-[var(--color-text-faint)]">
        Indicator states from public Binance market data via the Go API. Not financial advice.
        Alerts are visual only — browser notifications required for out-of-tab delivery.
      </footer>

      <SettingsModal
        open={settingsOpen}
        onClose={() => setSettingsOpen(false)}
        settings={scanner.settings}
        permission={scanner.notificationPermission}
        onChange={scanner.updateSettings}
        onEnableNotifications={() => void scanner.enableNotifications()}
        onImport={scanner.importState}
        exportState={scanner.exportState}
      />
    </div>
  );
}
