'use client';

import type { SymbolInfo } from '@trade-for-life/contracts';
import { formatAge, useNow } from '@/hooks/useNow';
import { useMarketSlice } from '@/hooks/useMarketStream';
import { decimalSign, formatDecimal } from '@/lib/paper/decimal';
import { formatAtTick, formatCompact } from '@/lib/trade/display';
import type { MarketStore } from '@/lib/trade/marketStore';
import { formatChange } from '@/lib/ui/format';

/** A ticker older than this shows its age: quiet pairs only update when they trade. */
const TICKER_AGE_SHOWN_MS = 10_000;

const toneFor = (sign: number) =>
  sign > 0
    ? 'text-[var(--color-bid)]'
    : sign < 0
      ? 'text-[var(--color-ask)]'
      : 'text-[var(--color-text-primary)]';

/**
 * The pair header: picker, last price, and Binance's rolling 24h figures from the stream's
 * `ticker`. When the stream is off (or has not sent a ticker yet) it falls back to the
 * universe snapshot's last price, 24h change and quote volume, and leaves the rest blank
 * rather than inventing them.
 */
export function PairHeader({
  store,
  info,
  baseAsset,
  tickSize,
  picker,
  children,
}: {
  store: MarketStore;
  info: SymbolInfo | undefined;
  baseAsset: string;
  tickSize: string | null;
  picker: React.ReactNode;
  /** Right-aligned actions: the simulated label and the top-up button. */
  children: React.ReactNode;
}) {
  const ticker = useMarketSlice(store, (s) => s.ticker);
  const now = useNow(ticker !== null);
  const age = ticker ? now - ticker.eventTime : 0;

  const sign = ticker ? decimalSign(ticker.changePercent) : Math.sign(info?.priceChangePercent24h ?? 0);
  const tone = toneFor(sign);

  const last = ticker
    ? formatAtTick(ticker.last, tickSize)
    : info
      ? formatAtTick(info.lastPrice.toFixed(8), tickSize)
      : '—';
  const change = ticker
    ? `${formatAtTick(ticker.change, tickSize, { signed: true })} ${formatDecimal(ticker.changePercent, { minFrac: 2, maxFrac: 2, signed: true })}%`
    : info
      ? formatChange(info.priceChangePercent24h)
      : '—';

  return (
    <header className="flex flex-wrap items-center gap-x-5 gap-y-2 bg-[var(--color-desk-panel)] px-3 py-2">
      <div className="flex min-w-0 items-center gap-3">
        {picker}
        <div className="flex flex-col leading-tight">
          <span className={`text-[18px] font-semibold tabular-nums ${tone}`} aria-label="Last price">
            {last}
          </span>
          {ticker && age > TICKER_AGE_SHOWN_MS ? (
            <span className="text-[11px] text-[var(--color-warn)]">Updated {formatAge(age)} ago</span>
          ) : !ticker && info ? (
            <span className="text-[11px] text-[var(--color-text-dim)]">From the market snapshot</span>
          ) : null}
        </div>
      </div>

      <dl className="flex min-w-0 flex-wrap items-center gap-x-5 gap-y-1 text-[12px]">
        <Stat label="24h change" value={change} valueClass={tone} />
        <Stat label="24h high" value={ticker ? formatAtTick(ticker.high, tickSize) : '—'} />
        <Stat label="24h low" value={ticker ? formatAtTick(ticker.low, tickSize) : '—'} />
        <Stat label={`24h vol (${baseAsset})`} value={ticker ? formatCompact(ticker.volume) : '—'} />
        <Stat
          label="24h vol (USDT)"
          value={ticker ? formatCompact(ticker.quoteVolume) : info ? formatCompact(info.quoteVolume24h) : '—'}
        />
      </dl>

      <div className="ml-auto flex flex-wrap items-center justify-end gap-2">{children}</div>
    </header>
  );
}

function Stat({ label, value, valueClass }: { label: string; value: string; valueClass?: string }) {
  return (
    <div className="flex flex-col leading-tight">
      <dt className="text-[11px] text-[var(--color-text-dim)]">{label}</dt>
      <dd className={`tabular-nums ${valueClass ?? 'text-[var(--color-text-primary)]'}`}>{value}</dd>
    </div>
  );
}
