'use client';

import { useId, useImperativeHandle, useState } from 'react';
import type { PaperAccount, PaperSide, PaperSymbolRules } from '@trade-for-life/contracts';
import { useMarketSlice } from '@/hooks/useMarketStream';
import type { SymbolRulesStatus } from '@/hooks/useSymbolRules';
import type { PaperClient } from '@/lib/api/paperClient';
import type { MarketStore } from '@/lib/trade/marketStore';
import { snapPrice } from '@/lib/trade/orderMath';
import { POST_ONLY_NOTE } from './formParts';
import { OcoForm } from './OcoForm';
import { OrderForm } from './OrderForm';
import { OrderTypeTabs, type OrderTab } from './OrderTypeTabs';

export interface OrderPanelHandle {
  /** Puts a price into both forms' price fields (a click on the order book). */
  applyPrice(price: string): void;
}

/**
 * The order entry panel: the order-type tabs (with the post-only and trailing options) and the
 * Buy and Sell forms.
 *
 * At `lg` and up the two forms sit side by side; below it a Buy/Sell switch shows one at a
 * time. Both stay mounted either way, so a half-typed draft (and its idempotency key) survives
 * the switch. The limit price lives here rather than in each form so a book click can set both
 * at once, and it starts at the last price, snapped to the tick, once both are known. The panel
 * is keyed by symbol by its parent, so switching pairs starts every draft fresh.
 */
export function OrderPanel({
  ref,
  store,
  symbol,
  baseAsset,
  quoteAsset,
  rules,
  rulesStatus,
  account,
  fallbackPrice,
  client,
  onPlaced,
}: {
  ref?: React.Ref<OrderPanelHandle>;
  store: MarketStore;
  symbol: string;
  baseAsset: string;
  quoteAsset: string;
  rules: PaperSymbolRules | null;
  rulesStatus: SymbolRulesStatus;
  account: PaperAccount | null;
  /** The universe snapshot's last price, when the stream has none. */
  fallbackPrice: string | null;
  client: PaperClient | null;
  onPlaced: () => void;
}) {
  const [tab, setTab] = useState<OrderTab>('LIMIT');
  const [prices, setPrices] = useState<Record<PaperSide, string>>({ BUY: '', SELL: '' });
  const [seeded, setSeeded] = useState(false);
  const [mobileSide, setMobileSide] = useState<PaperSide>('BUY');
  const [postOnly, setPostOnly] = useState(false);
  const [trailing, setTrailing] = useState(false);

  // Binance's per-pair permissions. OCO falls back to Limit if the rules arrive after it was
  // picked; trailing is simply off where it is not allowed.
  const unavailable: Partial<Record<OrderTab, string>> =
    rules && !rules.ocoAllowed ? { OCO: 'Not allowed for this pair' } : {};
  const activeTab: OrderTab = unavailable[tab] ? 'LIMIT' : tab;
  const trailingAllowed = rules?.allowTrailingStop ?? false;

  useImperativeHandle(
    ref,
    () => ({
      applyPrice(price: string) {
        setPrices({ BUY: price, SELL: price });
        setSeeded(true);
        setTab((t) => (t === 'MARKET' ? 'LIMIT' : t));
      },
    }),
    [],
  );

  // Read once for the seed (the selector returns null afterwards, so ticks stop re-rendering
  // the panel), and continuously only while a form needs it: the Market estimate, the
  // stop-loss/take-profit choice, and the OCO price rule. A plain Limit form does not.
  const streamSeed = useMarketSlice(store, (s) =>
    seeded ? null : (s.ticker?.last ?? s.trades[0]?.price ?? null),
  );
  const streamLast = useMarketSlice(store, (s) =>
    activeTab !== 'LIMIT' ? (s.trades[0]?.price ?? s.ticker?.last ?? null) : null,
  );

  // Seed both price fields with the last price once the tick is known (or known to be
  // unavailable). Adjusting state during render: React's pattern for state derived from a
  // value that arrives later, without an effect's extra paint.
  const seedSource = streamSeed ?? fallbackPrice;
  if (!seeded && seedSource && rulesStatus !== 'loading') {
    const seed = snapPrice(seedSource, rules?.tickSize);
    setSeeded(true);
    setPrices((p) => ({ BUY: p.BUY || seed, SELL: p.SELL || seed }));
  }

  const balance = (asset: string) =>
    account ? (account.balances.find((b) => b.asset === asset)?.free ?? '0') : null;
  const lastPrice = streamLast ?? (activeTab !== 'LIMIT' ? fallbackPrice : null);

  const common = {
    symbol,
    baseAsset,
    quoteAsset,
    rules,
    rulesStatus,
    lastPrice,
    client,
    onPlaced,
  };

  return (
    <section aria-label="Place order" className="flex flex-col px-3 pb-2">
      <div className="flex flex-wrap items-center justify-between gap-x-4 border-b border-[var(--color-desk-border)]">
        <OrderTypeTabs value={activeTab} onChange={setTab} unavailable={unavailable} />
        {activeTab === 'LIMIT' && (
          <Option label="Post-only" title={POST_ONLY_NOTE} checked={postOnly} onChange={setPostOnly} />
        )}
        {activeTab === 'STOP_LIMIT' && (
          <Option
            label="Trailing"
            title={
              trailingAllowed
                ? 'Trail the market by a percentage, starting now or from an optional activation price.'
                : 'Trailing stops are not allowed for this pair.'
            }
            checked={trailing && trailingAllowed}
            onChange={setTrailing}
            disabled={!trailingAllowed}
          />
        )}
      </div>

      <div
        role="radiogroup"
        aria-label="Side"
        className="mt-2 grid grid-cols-2 gap-1 rounded bg-[var(--color-desk-field)] p-0.5 lg:hidden"
      >
        {(['BUY', 'SELL'] as const).map((s) => {
          const active = mobileSide === s;
          return (
            <button
              key={s}
              type="button"
              role="radio"
              aria-checked={active}
              onClick={() => setMobileSide(s)}
              className={`rounded py-1.5 text-[13px] font-semibold focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] ${
                active ? 'text-[var(--color-on-signal)]' : 'text-[var(--color-text-muted)]'
              }`}
              style={
                active
                  ? { backgroundColor: s === 'BUY' ? 'var(--color-bid)' : 'var(--color-ask)' }
                  : undefined
              }
            >
              {s === 'BUY' ? 'Buy' : 'Sell'}
            </button>
          );
        })}
      </div>

      <div className="mt-2 grid gap-x-6 gap-y-3 lg:grid-cols-2">
        {(['BUY', 'SELL'] as const).map((s) => (
          <div key={s} className={`min-w-0 ${mobileSide === s ? '' : 'max-lg:hidden'}`}>
            {activeTab === 'OCO' ? (
              <OcoForm
                {...common}
                side={s}
                available={balance(s === 'BUY' ? quoteAsset : baseAsset)}
                price={prices[s]}
                onPriceChange={(p) => setPrices((prev) => ({ ...prev, [s]: p }))}
              />
            ) : (
              <OrderForm
                {...common}
                tab={activeTab}
                postOnly={postOnly}
                trailing={trailing && trailingAllowed}
                side={s}
                available={balance(s === 'BUY' ? quoteAsset : baseAsset)}
                price={prices[s]}
                onPriceChange={(p) => setPrices((prev) => ({ ...prev, [s]: p }))}
              />
            )}
          </div>
        ))}
      </div>
    </section>
  );
}

/**
 * A form option checkbox. The label is tied to the input by id, and the explanation is the
 * input's accessible description, so assistive tech announces "Post-only, checkbox" plus what
 * it does rather than the checkbox's value.
 */
function Option({
  label,
  title,
  checked,
  onChange,
  disabled,
}: {
  label: string;
  title: string;
  checked: boolean;
  onChange: (checked: boolean) => void;
  disabled?: boolean;
}) {
  const id = useId();
  return (
    <div
      title={title}
      className={`relative flex items-center gap-1.5 py-2 text-[12px] ${
        disabled ? 'text-[var(--color-text-faint)]' : 'text-[var(--color-text-secondary)]'
      }`}
    >
      <input
        id={id}
        type="checkbox"
        checked={checked}
        disabled={disabled}
        onChange={(e) => onChange(e.target.checked)}
        aria-describedby={`${id}-why`}
        className="accent-[var(--color-warn)] disabled:cursor-not-allowed"
      />
      <label htmlFor={id} className={disabled ? 'cursor-not-allowed' : 'cursor-pointer'}>
        {label}
      </label>
      <span id={`${id}-why`} className="sr-only">
        {title}
      </span>
    </div>
  );
}
