'use client';

import type { FuturesPremiumIndex } from '@trade-for-life/contracts';
import { formatAtTick } from '@/lib/trade/display';
import { formatCountdown, formatFundingRate } from '@/lib/futures/display';

/** Futures symbols offered in the picker; any listed USDT perpetual can be typed in. */
export const FUTURES_SYMBOLS = ['BTCUSDT', 'ETHUSDT', 'SOLUSDT', 'BNBUSDT', 'XRPUSDT', 'DOGEUSDT'] as const;

function Stat({ label, value, tone }: { label: string; value: string; tone?: 'up' | 'down' }) {
  const color =
    tone === 'up' ? 'text-[var(--color-bid)]' : tone === 'down' ? 'text-[var(--color-ask)]' : 'text-[var(--color-text-primary)]';
  return (
    <div className="flex min-w-0 flex-col">
      <span className="text-[11px] text-[var(--color-text-dim)]">{label}</span>
      <span className={`truncate text-[13px] tabular-nums ${color}`}>{value}</span>
    </div>
  );
}

/**
 * The futures pair header: symbol choice, last and mark price, index, the funding rate and a
 * countdown to the next settlement, all from the public premium index. `now` ticks once a second
 * for the countdown. A stale or missing index says so instead of showing old numbers as live.
 */
export function FuturesHeader({
  symbol,
  premium,
  stale,
  now,
  onSymbol,
  tickSize,
  children,
}: {
  symbol: string;
  /** The symbol's price tick, so prices print on its grid; null until the rules load. */
  tickSize: string | null;
  premium: FuturesPremiumIndex | null;
  stale: boolean;
  now: number;
  onSymbol: (symbol: string) => void;
  children?: React.ReactNode;
}) {
  const rate = premium?.lastFundingRate ?? null;
  const rateTone = rate === null ? undefined : rate.startsWith('-') ? 'down' : 'up';
  return (
    <header className="flex shrink-0 flex-wrap items-center gap-x-6 gap-y-2 border-b border-[var(--color-desk-border)] bg-[var(--color-desk-panel)] px-3 py-2">
      <form
        className="flex items-center gap-2"
        onSubmit={(e) => {
          e.preventDefault();
          const value = new FormData(e.currentTarget).get('symbol');
          if (typeof value === 'string' && value.trim()) onSymbol(value.trim().toUpperCase());
        }}
      >
        <label className="sr-only" htmlFor="futures-symbol">
          Symbol
        </label>
        <input
          id="futures-symbol"
          name="symbol"
          key={symbol}
          defaultValue={symbol}
          list="futures-symbols"
          spellCheck={false}
          autoComplete="off"
          className="w-32 rounded bg-[var(--color-desk-field)] px-2 py-1 text-[15px] font-semibold uppercase text-[var(--color-text-primary)] outline-none focus:ring-2 focus:ring-[var(--color-accent)]"
        />
        <datalist id="futures-symbols">
          {FUTURES_SYMBOLS.map((s) => (
            <option key={s} value={s} />
          ))}
        </datalist>
        <span className="rounded bg-[var(--color-desk-field)] px-1.5 py-0.5 text-[11px] text-[var(--color-text-muted)]">Perp</span>
      </form>
      <Stat label="Last" value={premium?.lastPrice ? formatAtTick(premium.lastPrice, tickSize) : '—'} />
      <Stat label="Mark" value={premium ? formatAtTick(premium.markPrice, tickSize) : '—'} />
      <Stat label="Index" value={premium?.indexPrice ? formatAtTick(premium.indexPrice, tickSize) : '—'} />
      <Stat label="Funding" value={formatFundingRate(rate)} tone={rateTone} />
      <Stat
        label="Next funding"
        value={premium?.nextFundingTime ? formatCountdown(premium.nextFundingTime - now) : '—'}
      />
      {stale && (
        <span role="status" className="text-[12px] text-[var(--color-warn)]">
          Prices are stale
        </span>
      )}
      <div className="ml-auto flex items-center gap-2">{children}</div>
    </header>
  );
}
