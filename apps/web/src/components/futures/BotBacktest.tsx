'use client';

import { useState } from 'react';
import type {
  SignalBotBacktestCloseKind,
  SignalBotBacktestRequest,
  SignalBotBacktestResult,
  SignalBotBacktestSkipReason,
} from '@trade-for-life/contracts';
import { ApiError } from '@/lib/api/marketData';
import type { PaperFuturesClient } from '@/lib/api/paperFuturesClient';
import { describePaperError } from '@/lib/paper/errors';
import { decimalSign, formatPrice, formatQuote } from '@/lib/paper/decimal';
import { TradeField } from '@/components/trade/TradeField';

/** The bot settings a backtest replays: the form above, whether saved or not. */
export type BacktestSettings = Omit<SignalBotBacktestRequest, 'startingBalance' | 'from' | 'to'>;

const RANGES = [7, 30, 90] as const;
const DAY_MS = 24 * 60 * 60 * 1000;

const CLOSE_TEXT: Record<SignalBotBacktestCloseKind, string> = {
  STOP_LOSS: 'Stop-loss',
  TAKE_PROFIT: 'Take-profit',
  REVERSAL: 'Reversed',
  OPEN: 'Still open',
};

const TABLE = 'w-full min-w-[44rem] border-collapse text-[12px]';
const TH = 'px-3 py-2 text-left font-normal text-[var(--color-text-dim)]';
const TD = 'px-3 py-1.5 tabular-nums text-[var(--color-text-primary)]';

function signedClass(value: string): string {
  const sign = decimalSign(value);
  return sign > 0 ? 'text-[var(--color-bid)]' : sign < 0 ? 'text-[var(--color-ask)]' : 'text-[var(--color-text-primary)]';
}

/** `09 Nov 14:00` in the viewer's zone: backtest trades span weeks, so the date matters. */
function formatWhen(iso: string): string {
  return new Date(iso).toLocaleString('en-GB', {
    day: '2-digit',
    month: 'short',
    hour: '2-digit',
    minute: '2-digit',
    hour12: false,
  });
}

/**
 * Replays the bot settings over stored crossover signals (every symbol, not only the watchlist)
 * and shows what they would have earned.
 */
export function BotBacktest({
  client,
  settings,
  reasonText,
}: {
  client: PaperFuturesClient | null;
  settings: BacktestSettings;
  reasonText: Record<SignalBotBacktestSkipReason, string>;
}) {
  const [balance, setBalance] = useState('1000');
  const [days, setDays] = useState<(typeof RANGES)[number]>(30);
  const [running, setRunning] = useState(false);
  const [error, setError] = useState<{ text: string; retry: boolean } | null>(null);
  const [result, setResult] = useState<SignalBotBacktestResult | null>(null);

  async function run() {
    if (!client) return;
    setRunning(true);
    setError(null);
    const to = new Date();
    try {
      setResult(
        await client.backtestBot({
          ...settings,
          startingBalance: balance,
          from: new Date(to.getTime() - days * DAY_MS).toISOString(),
          to: to.toISOString(),
        }),
      );
    } catch (err) {
      setError({ text: describePaperError(err), retry: err instanceof ApiError && err.code === 'PAPER_BACKTEST_BUSY' });
    } finally {
      setRunning(false);
    }
  }

  const s = result?.summary;
  const oldest = result?.range.oldestSignal;
  const shortHistory = result && (!oldest || Date.parse(oldest) > Date.parse(result.range.from));
  const skips = result
    ? (Object.entries(result.skips) as [SignalBotBacktestSkipReason, number][]).sort((a, b) => b[1] - a[1])
    : [];

  return (
    <section aria-labelledby="bot-backtest" className="flex flex-col gap-3 border-t border-[var(--color-desk-border)] pt-3">
      <h3 id="bot-backtest" className="text-[13px] font-semibold text-[var(--color-text-primary)]">
        Backtest these settings
      </h3>
      <p className="text-[12px] leading-relaxed text-[var(--color-text-secondary)]">
        Replays the stored {settings.timeframe} crossovers of every USDT perpetual, not only your watchlist, with the
        settings above. Entries and exits use 15-minute mark-price candles; when one candle touches both the stop-loss
        and the take-profit, the stop-loss is assumed. Funding is not included. Nothing is traded.
      </p>
      <div className="flex flex-wrap items-center gap-2">
        <div className="w-44">
          <TradeField label="Start with" unit="USDT" value={balance} onChange={setBalance} />
        </div>
        <div role="group" aria-label="Range" className="flex gap-1">
          {RANGES.map((d) => (
            <button
              key={d}
              type="button"
              aria-pressed={days === d}
              onClick={() => setDays(d)}
              className={`rounded px-2.5 py-1.5 text-[12px] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] ${
                days === d
                  ? 'bg-[var(--color-desk-field)] text-[var(--color-text-primary)]'
                  : 'text-[var(--color-text-dim)]'
              }`}
            >
              {d} days
            </button>
          ))}
        </div>
        <button
          type="button"
          onClick={run}
          disabled={running || !client}
          className="ml-auto rounded bg-[var(--color-accent)] px-3 py-1.5 text-[13px] font-semibold text-[var(--color-on-signal)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] disabled:opacity-50"
        >
          {running ? 'Running…' : error?.retry ? 'Retry' : 'Run backtest'}
        </button>
      </div>
      <div aria-live="polite" className="text-[12px]">
        {error && (
          <p role="alert" className="text-[var(--color-ask)]">
            {error.text}
          </p>
        )}
        {shortHistory && (
          <p className="text-[var(--color-text-dim)]">
            {oldest
              ? `Stored ${settings.timeframe} signals start ${formatWhen(oldest)}, so the range is shorter than asked.`
              : `No ${settings.timeframe} signals are stored yet.`}
          </p>
        )}
      </div>

      {s && (
        <dl className="grid grid-cols-2 gap-3 sm:grid-cols-4">
          <div>
            <dt className="text-[12px] text-[var(--color-text-dim)]">Net PnL</dt>
            <dd className={`mt-1 text-[16px] font-semibold tabular-nums ${signedClass(s.netPnl)}`}>
              {formatQuote(s.netPnl, true)} USDT
            </dd>
            <dd className="text-[11px] text-[var(--color-text-dim)]">after {formatQuote(s.fees)} USDT fees</dd>
          </div>
          <div>
            <dt className="text-[12px] text-[var(--color-text-dim)]">Ending equity</dt>
            <dd className="mt-1 text-[16px] font-semibold tabular-nums text-[var(--color-text-primary)]">
              {formatQuote(s.endingEquity)} USDT
            </dd>
            <dd className={`text-[11px] tabular-nums ${signedClass(s.returnPct)}`}>
              {decimalSign(s.returnPct) > 0 ? '+' : ''}
              {s.returnPct}% · {s.openPositions} open ({formatQuote(s.unrealizedPnl, true)})
            </dd>
          </div>
          <div>
            <dt className="text-[12px] text-[var(--color-text-dim)]">Win rate</dt>
            <dd className="mt-1 text-[16px] font-semibold tabular-nums text-[var(--color-text-primary)]">
              {s.trades > 0 ? `${s.winRate}%` : '—'}
            </dd>
            <dd className="text-[11px] text-[var(--color-text-dim)]">
              {s.wins} of {s.trades} closed · {s.signals} signals
            </dd>
          </div>
          <div>
            <dt className="text-[12px] text-[var(--color-text-dim)]">Max drawdown</dt>
            <dd className="mt-1 text-[16px] font-semibold tabular-nums text-[var(--color-ask)]">
              {formatQuote(s.maxDrawdown)} USDT
            </dd>
            <dd className="text-[11px] text-[var(--color-text-dim)]">
              won {formatQuote(s.grossProfit)} · lost {formatQuote(s.grossLoss)}
            </dd>
          </div>
        </dl>
      )}

      {skips.length > 0 && (
        <ul className="flex flex-wrap gap-x-4 gap-y-1 text-[12px] text-[var(--color-text-dim)]">
          {skips.map(([reason, count]) => (
            <li key={reason}>
              {reasonText[reason]}: <span className="tabular-nums text-[var(--color-text-primary)]">{count}</span>
            </li>
          ))}
        </ul>
      )}

      {result && result.trades.length > 0 && (
        <div className="overflow-x-auto">
          <table className={TABLE}>
            <thead>
              <tr>
                {['Opened', 'Symbol', 'Side', 'Entry', 'Exit', 'Closed', 'Exit price', 'Net PnL'].map((h) => (
                  <th key={h} className={TH}>
                    {h}
                  </th>
                ))}
              </tr>
            </thead>
            <tbody>
              {result.trades.map((t) => (
                <tr key={`${t.symbol}-${t.entryTime}`} className="border-t border-[var(--color-desk-border)]">
                  <td className={TD}>{formatWhen(t.entryTime)}</td>
                  <td className={TD}>
                    {t.symbol} <span className="text-[var(--color-text-dim)]">{t.leverage}×</span>
                  </td>
                  <td className={`${TD} ${t.direction === 'UP' ? 'text-[var(--color-bid)]' : 'text-[var(--color-ask)]'}`}>
                    {t.direction === 'UP' ? 'Long' : 'Short'}
                  </td>
                  <td className={TD}>{formatPrice(t.entryPrice)}</td>
                  <td className={TD}>{CLOSE_TEXT[t.closeKind]}</td>
                  <td className={TD}>{t.exitTime ? formatWhen(t.exitTime) : '—'}</td>
                  <td className={TD}>{formatPrice(t.exitPrice)}</td>
                  <td className={`${TD} ${signedClass(t.netPnl)}`}>{formatQuote(t.netPnl, true)} USDT</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </section>
  );
}
