'use client';

import type { FuturesPremiumIndex } from '@trade-for-life/contracts';
import { SymbolPicker } from '@/components/trade/SymbolPicker';
import { useMarketSlice } from '@/hooks/useMarketStream';
import type { UniverseResult } from '@/hooks/useUniverse';
import { decimalSign, formatDecimal } from '@/lib/paper/decimal';
import { baseOf, formatAtTick, formatCompact } from '@/lib/trade/display';
import type { MarketStore } from '@/lib/trade/marketStore';
import { formatCountdown, formatFundingRate } from '@/lib/futures/display';


function Stat({ label, value, tone }: { label: string; value: string; tone?: 'up' | 'down' }) {
  const color =
    tone === 'up' ? 'text-[var(--color-bid)]' : tone === 'down' ? 'text-[var(--color-ask)]' : 'text-[var(--color-text-primary)]';
  return (
    <div className="flex min-w-0 flex-col leading-tight">
      <dt className="text-[11px] text-[var(--color-text-dim)]">{label}</dt>
      <dd className={`truncate text-[12px] tabular-nums ${color}`}>{value}</dd>
    </div>
  );
}

const toneOf = (value: string | null | undefined): 'up' | 'down' | undefined => {
  const sign = decimalSign(value);
  return sign > 0 ? 'up' : sign < 0 ? 'down' : undefined;
};

/**
 * The futures pair header, laid out like Binance USDⓈ-M: symbol and "Perpetual", the last price
 * large and coloured by the 24h change, then mark, index, funding with its countdown, and the
 * rolling 24h figures. Last and 24h come from the futures market stream's `ticker`; mark, index
 * and funding from the premium index (whose last price stands in until the stream sends one).
 * `now` ticks once a second for the countdown. Missing or stale data says so rather than
 * showing old numbers as live.
 */
export function FuturesHeader({
  symbol,
  store,
  premium,
  stale,
  now,
  onSymbol,
  universe,
  tickSize,
  children,
}: {
  symbol: string;
  store: MarketStore;
  /** The symbol's price tick, so prices print on its grid; null until the rules load. */
  tickSize: string | null;
  premium: FuturesPremiumIndex | null;
  stale: boolean;
  now: number;
  onSymbol: (symbol: string) => void;
  /** Pairs for the picker. shortcut: the spot universe, since no futures universe endpoint exists; a spot-only pair opens and its rules fetch fails with a visible error. Add `/v1/futures/universe` if that bites. */
  universe: UniverseResult;
  children?: React.ReactNode;
}) {
  const ticker = useMarketSlice(store, (s) => s.ticker);
  const rate = premium?.lastFundingRate ?? null;
  const last = ticker?.last ?? premium?.lastPrice ?? null;
  const changeTone = toneOf(ticker?.changePercent);
  const base = baseOf(symbol);
  return (
    <header className="flex flex-wrap items-center gap-x-6 gap-y-2 bg-[var(--color-desk-panel)] px-3 py-2">
      <div className="flex flex-col leading-tight">
        <SymbolPicker
          symbol={symbol}
          baseAsset={base}
          quoteAsset={symbol.slice(base.length) || 'USDT'}
          universe={universe.symbols}
          universeStatus={universe.status}
          onSelect={onSymbol}
        />
        <span className="px-1.5 text-[11px] text-[var(--color-text-dim)] underline decoration-dotted underline-offset-2">
          Perpetual
        </span>
      </div>
      <span
        aria-label="Last price"
        className={`text-[20px] font-semibold tabular-nums ${
          changeTone === 'up' ? 'text-[var(--color-bid)]' : changeTone === 'down' ? 'text-[var(--color-ask)]' : 'text-[var(--color-text-primary)]'
        }`}
      >
        {last ? formatAtTick(last, tickSize) : '—'}
      </span>
      <dl className="flex min-w-0 flex-wrap items-center gap-x-6 gap-y-1">
        <Stat label="Mark" value={premium ? formatAtTick(premium.markPrice, tickSize) : '—'} />
        <Stat label="Index" value={premium?.indexPrice ? formatAtTick(premium.indexPrice, tickSize) : '—'} />
        <Stat
          label="Funding / Countdown"
          value={`${formatFundingRate(rate)} / ${premium?.nextFundingTime ? formatCountdown(premium.nextFundingTime - now) : '—'}`}
          tone={toneOf(rate)}
        />
        <Stat
          label="24h Change"
          value={
            ticker
              ? `${formatAtTick(ticker.change, tickSize, { signed: true })} ${formatDecimal(ticker.changePercent, { minFrac: 2, maxFrac: 2, signed: true })}%`
              : '—'
          }
          tone={changeTone}
        />
        <Stat label="24h High" value={ticker ? formatAtTick(ticker.high, tickSize) : '—'} />
        <Stat label="24h Low" value={ticker ? formatAtTick(ticker.low, tickSize) : '—'} />
        <Stat label={`24h Volume(${base})`} value={ticker ? formatCompact(ticker.volume) : '—'} />
        <Stat label="24h Volume(USDT)" value={ticker ? formatCompact(ticker.quoteVolume) : '—'} />
      </dl>
      {stale && (
        <span role="status" className="text-[12px] text-[var(--color-warn)]">
          Prices are stale
        </span>
      )}
      <div className="ml-auto flex items-center gap-2">{children}</div>
    </header>
  );
}
