'use client';

import { useEffect } from 'react';
import { useScanner } from '@/hooks/useScanner';
import { AccountBar } from './AccountBar';
import { MigrationPrompt } from './MigrationPrompt';
import { ScreenerTable } from './ScreenerTable';
import { StatusBar } from './StatusBar';
import { WatchlistPanel } from './WatchlistPanel';
import { AlertFeed } from './AlertFeed';
import { SettingsPanel } from './SettingsPanel';

export function ScannerApp() {
  const scanner = useScanner();
  const { start } = scanner;

  useEffect(() => {
    start();
  }, [start]);

  return (
    <main className="mx-auto flex max-w-[100rem] flex-col gap-4 p-4">
      <header className="flex flex-wrap items-baseline gap-3">
        <h1 className="text-xl font-semibold">EMA Trend Scanner</h1>
        <p className="text-sm text-[var(--color-text-muted)]">
          Binance USDT spot · EMA {scanner.settings.emaPeriods.join('/')} · confirms on{' '}
          {scanner.settings.minAlignedTimeframes}+ timeframes including{' '}
          {scanner.settings.anchorTimeframe}
        </p>
        <AccountBar />
      </header>

      <MigrationPrompt
        mode={scanner.storage.mode}
        accountEmpty={scanner.storage.accountEmpty}
        loading={scanner.storage.loading}
      />

      {scanner.banner && (
        <div
          role="status"
          className={[
            'flex items-center gap-3 rounded border px-3 py-2 text-sm',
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

      <div className="grid grid-cols-[minmax(0,1fr)] gap-4 lg:grid-cols-[minmax(0,1fr)_22rem]">
        <ScreenerTable
          results={scanner.results}
          watchlist={scanner.watchlist}
          onToggleWatch={scanner.toggleWatch}
        />

        <aside className="flex flex-col gap-4">
          <WatchlistPanel
            watchlist={scanner.watchlist}
            results={scanner.results}
            settings={scanner.settings}
            onToggleWatch={scanner.toggleWatch}
          />
          <AlertFeed alerts={scanner.alerts} onClear={scanner.clearAlerts} />
          <SettingsPanel
            settings={scanner.settings}
            permission={scanner.notificationPermission}
            onChange={scanner.updateSettings}
            onEnableNotifications={() => void scanner.enableNotifications()}
            onImport={scanner.importState}
            exportState={scanner.exportState}
          />
        </aside>
      </div>

      <footer className="rounded border border-[var(--color-border-subtle)] px-3 py-2 text-xs text-[var(--color-text-muted)]">
        This tool reports technical indicator states from public Binance market data. It is not
        financial advice and its signals are not trading recommendations. Alerts are visual only —
        there is no sound channel, so an alert reaches you outside this tab only when browser
        notifications are enabled.
      </footer>
    </main>
  );
}
