'use client';

import type { ScanResult, ScannerSettings, Timeframe } from '@/types';
import { TrendBadge } from './TrendBadge';
import { ChartLinks } from './ChartLinks';

function stateLabel(state: string): string {
  switch (state) {
    case 'FORMING_UP':
      return 'forming up';
    case 'FORMING_DOWN':
      return 'forming down';
    case 'ESTABLISHED_UP':
      return 'up trend';
    case 'ESTABLISHED_DOWN':
      return 'down trend';
    default:
      return 'neutral';
  }
}

export function WatchlistPanel({
  watchlist,
  results,
  settings,
  onToggleWatch,
}: {
  watchlist: string[];
  results: ScanResult[];
  settings: ScannerSettings;
  onToggleWatch: (symbol: string) => void;
}) {
  const bySymbol = new Map(results.map((r) => [r.symbol, r]));

  if (watchlist.length === 0) {
    return (
      <section className="rounded border border-[var(--color-border-subtle)] p-4 text-sm text-[var(--color-text-muted)]">
        <h2 className="mb-1 font-medium text-[var(--color-text-primary)]">Watchlist</h2>
        Nothing watched yet. Use the ☆ button on any screener row to add a pair; watched pairs get
        live candle-close updates and EMA convergence alerts.
      </section>
    );
  }

  return (
    <section className="rounded border border-[var(--color-border-subtle)]">
      <h2 className="border-b border-[var(--color-border-subtle)] px-3 py-2 font-medium">
        Watchlist ({watchlist.length})
      </h2>
      <ul className="divide-y divide-[var(--color-border-subtle)]">
        {watchlist.map((symbol) => {
          const row = bySymbol.get(symbol);
          const analyses = row?.analyses ?? {};

          return (
            <li key={symbol} className="flex flex-col gap-2 px-3 py-2 text-sm">
              <div className="flex items-center gap-2">
                <span className="font-medium">{symbol}</span>
                {row?.mtf && (
                  <span
                    className={[
                      'rounded border px-1 text-xs',
                      row.mtf.direction === 'UP'
                        ? 'border-[var(--color-up)] text-[var(--color-up)]'
                        : 'border-[var(--color-down)] text-[var(--color-down)]',
                    ].join(' ')}
                  >
                    {row.mtf.direction === 'UP' ? '▲' : '▼'} {row.mtf.timeframes.join('+')}
                  </span>
                )}
                {row && (
                  <ChartLinks
                    symbol={symbol}
                    baseAsset={row.baseAsset}
                    quoteAsset={row.quoteAsset}
                    timeframe={row.formingTimeframes[0] ?? '1h'}
                  />
                )}
                <button
                  type="button"
                  onClick={() => onToggleWatch(symbol)}
                  className="ml-auto text-xs text-[var(--color-text-muted)] hover:text-[var(--color-down)]"
                >
                  Remove
                </button>
              </div>

              <div className="flex flex-wrap gap-2 text-xs text-[var(--color-text-muted)]">
                {settings.enabledTimeframes.map((tf: Timeframe) => {
                  const analysis = analyses[tf];
                  if (!analysis) {
                    return (
                      <span key={tf} className="opacity-50">
                        {tf}: —
                      </span>
                    );
                  }

                  if (analysis.insufficientHistory) {
                    return (
                      <span key={tf} className="opacity-70">
                        {tf}: not enough history
                      </span>
                    );
                  }

                  if (analysis.state === 'FORMING_UP' || analysis.state === 'FORMING_DOWN') {
                    return (
                      <span key={tf} className="flex items-center gap-1">
                        <TrendBadge analysis={analysis} />
                        {analysis.crossedOnLastCandle && <span title="7/25 cross this candle">⤫</span>}
                      </span>
                    );
                  }

                  return (
                    <span key={tf} className={analysis.inTouchBand ? 'text-[var(--color-warn)]' : ''}>
                      {tf}: {stateLabel(analysis.state)} ·{' '}
                      <span className="tabular">{(analysis.emaDistance * 100).toFixed(2)}%</span>
                      {analysis.inTouchBand && ' (touching)'}
                      {analysis.crossedOnLastCandle && (
                        <span title="7/25 cross this candle"> ⤫ cross</span>
                      )}
                    </span>
                  );
                })}
              </div>
            </li>
          );
        })}
      </ul>
    </section>
  );
}
