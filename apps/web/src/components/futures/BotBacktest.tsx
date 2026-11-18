'use client';

import { useState } from 'react';
import type { SignalBotBacktestRequest, SignalBotBacktestResult, SignalBotBacktestSkipReason } from '@trade-for-life/contracts';
import { ApiError } from '@/lib/api/marketData';
import type { PaperFuturesClient } from '@/lib/api/paperFuturesClient';
import { describePaperError } from '@/lib/paper/errors';
import { decimalSign, formatPrice, formatQuote } from '@/lib/paper/decimal';
import { BOT_BACKTEST_CLOSE_TEXT, BOT_REASON_TEXT } from '@/lib/futures/bot';
import { TradeField } from '@/components/trade/TradeField';
import { FormNote } from '@/components/trade/formParts';
import { Segmented } from '@/components/ui/Segmented';
import { StatGrid, StatTile } from './BotSummary';
import { BotRow, BotTable, TD, directionClass, formatWhen, signedClass } from './BotTables';

/** The bot settings a backtest replays: the form's, whether saved or not. */
export type BacktestSettings = Omit<SignalBotBacktestRequest, 'startingBalance' | 'from' | 'to'>;

const RANGES = [
  { value: '7', label: '7 days' },
  { value: '30', label: '30 days' },
  { value: '90', label: '90 days' },
] as const;
type Range = (typeof RANGES)[number]['value'];
const DAY_MS = 24 * 60 * 60 * 1000;

/**
 * Replays the bot settings over stored crossover signals (every symbol, not only the watchlist)
 * and shows what they would have earned.
 */
export function BotBacktest({ client, settings }: { client: PaperFuturesClient | null; settings: BacktestSettings }) {
  const [balance, setBalance] = useState('1000');
  const [days, setDays] = useState<Range>('30');
  const [running, setRunning] = useState(false);
  const [error, setError] = useState<{ text: string; retry: boolean } | null>(null);
  const [result, setResult] = useState<SignalBotBacktestResult | null>(null);

  // The server refuses a trailing stop: the replay has no spot EMA7 to trail on.
  const trailing = settings.trailingStop === 'EMA7';

  async function run() {
    if (!client || trailing) return;
    setRunning(true);
    setError(null);
    const to = new Date();
    try {
      setResult(
        await client.backtestBot({
          ...settings,
          startingBalance: balance,
          from: new Date(to.getTime() - Number(days) * DAY_MS).toISOString(),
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
    <div className="flex flex-col gap-3 p-3">
      <p className="text-[12px] leading-relaxed text-[var(--color-text-secondary)]">
        Replays the stored {settings.timeframe} crossovers of every USDT perpetual, not only your watchlist, with the
        settings in the form (saved or not). Entries and exits use 15-minute mark-price candles; when one candle touches
        both the stop-loss and the take-profit, the stop-loss is assumed. Funding is not included. Nothing is traded.
      </p>
      {trailing && (
        <FormNote>
          The backtest replays a fixed stop-loss only. Set the stop-loss mode to Fixed to run it.
        </FormNote>
      )}
      <div className="flex flex-wrap items-center gap-2">
        <div className="w-44">
          <TradeField label="Start with" unit="USDT" value={balance} onChange={setBalance} />
        </div>
        <Segmented label="Range" value={days} options={RANGES} onChange={setDays} />
        <button
          type="button"
          onClick={run}
          disabled={running || !client || trailing}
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
        <StatGrid>
          <StatTile
            label="Net PnL"
            value={`${formatQuote(s.netPnl, true)} USDT`}
            valueClass={signedClass(s.netPnl)}
            sub={`after ${formatQuote(s.fees)} USDT fees`}
          />
          <StatTile
            label="Ending equity"
            value={`${formatQuote(s.endingEquity)} USDT`}
            sub={
              <span className={signedClass(s.returnPct)}>
                {decimalSign(s.returnPct) > 0 ? '+' : ''}
                {s.returnPct}% · {s.openPositions} open ({formatQuote(s.unrealizedPnl, true)})
              </span>
            }
          />
          <StatTile
            label="Win rate"
            value={s.trades > 0 ? `${s.winRate}%` : '—'}
            sub={`${s.wins} of ${s.trades} closed · ${s.signals} signals`}
          />
          <StatTile
            label="Max drawdown"
            value={`${formatQuote(s.maxDrawdown)} USDT`}
            valueClass="text-[var(--color-ask)]"
            sub={`won ${formatQuote(s.grossProfit)} · lost ${formatQuote(s.grossLoss)}`}
          />
        </StatGrid>
      )}

      {skips.length > 0 && (
        <ul className="flex flex-wrap gap-x-4 gap-y-1 text-[12px] text-[var(--color-text-dim)]">
          {skips.map(([reason, count]) => (
            <li key={reason}>
              {BOT_REASON_TEXT[reason]}: <span className="tabular-nums text-[var(--color-text-primary)]">{count}</span>
            </li>
          ))}
        </ul>
      )}

      {result && result.trades.length > 0 && (
        <BotTable headers={['Opened', 'Symbol', 'Side', 'Entry', 'Exit', 'Closed', 'Exit price', 'Net PnL']}>
          {result.trades.map((t) => (
            <BotRow key={`${t.symbol}-${t.entryTime}`}>
              <td className={TD}>{formatWhen(t.entryTime)}</td>
              <td className={TD}>
                {t.symbol} <span className="text-[var(--color-text-dim)]">{t.leverage}×</span>
              </td>
              <td className={`${TD} ${directionClass(t.direction)}`}>{t.direction === 'UP' ? 'Long' : 'Short'}</td>
              <td className={TD}>{formatPrice(t.entryPrice)}</td>
              <td className={TD}>{BOT_BACKTEST_CLOSE_TEXT[t.closeKind]}</td>
              <td className={TD}>{t.exitTime ? formatWhen(t.exitTime) : '—'}</td>
              <td className={TD}>{formatPrice(t.exitPrice)}</td>
              <td className={`${TD} ${signedClass(t.netPnl)}`}>{formatQuote(t.netPnl, true)} USDT</td>
            </BotRow>
          ))}
        </BotTable>
      )}
    </div>
  );
}
