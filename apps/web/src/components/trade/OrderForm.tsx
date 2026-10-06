'use client';

import { useId, useState } from 'react';
import type {
  PaperOrderType,
  PaperSide,
  PaperSymbolRules,
  PlacePaperOrderRequest,
} from '@trade-for-life/contracts';
import type { SymbolRulesStatus } from '@/hooks/useSymbolRules';
import type { PaperClient } from '@/lib/api/paperClient';
import { formatQuantity, formatQuote, isDecimalInput } from '@/lib/paper/decimal';
import { describePaperError } from '@/lib/paper/errors';
import { ORDER_TYPE_LABEL, formatAtStep, formatAtTick } from '@/lib/trade/display';
import { isPositive, parseFixed } from '@/lib/trade/fixed';
import {
  QUOTE_DECIMALS,
  belowMinNotional,
  bipsToPercent,
  buyReserve,
  clampInputDecimals,
  maxFeeRate,
  notional,
  orderTotal,
  percentOfBalance,
  percentToBips,
  sliderQuantityBuy,
  sliderQuantitySell,
  sliderQuoteBuy,
  snapPrice,
  snapQuantity,
  stepDecimals,
  stopOrderType,
  trailingBounds,
} from '@/lib/trade/orderMath';
import {
  FormMessages,
  FormNote,
  POST_ONLY_NOTE,
  STOP_NOTE,
  SubmitButton,
  SummaryRow,
  describePlacement,
  useDraftKey,
} from './formParts';
import type { OrderTab } from './OrderTypeTabs';
import { PercentSlider } from './PercentSlider';
import { TradeField } from './TradeField';

export interface OrderFormProps {
  side: PaperSide;
  /** Limit, Market or Stop-limit; OCO has its own form. */
  tab: Exclude<OrderTab, 'OCO'>;
  /** Limit tab: send `LIMIT_MAKER` instead of `LIMIT`. */
  postOnly: boolean;
  /** Stop-limit tab: trail by a percentage, with an optional activation price in place of the stop. */
  trailing: boolean;
  symbol: string;
  baseAsset: string;
  quoteAsset: string;
  rules: PaperSymbolRules | null;
  rulesStatus: SymbolRulesStatus;
  /** Free balance of what this side spends: USDT for Buy, the base asset for Sell. Null while loading. */
  available: string | null;
  /** Last traded price: the Market Sell estimate and the stop-loss/take-profit choice. */
  lastPrice: string | null;
  /** The limit price, shared with the panel so a book click can set it. */
  price: string;
  onPriceChange: (price: string) => void;
  client: PaperClient | null;
  onPlaced: () => void;
}

/**
 * One side's single-order form (Buy or Sell) for the Limit, Market and Stop-limit tabs.
 *
 * Inputs are trimmed to the symbol's grid while typing and snapped onto it when they lose
 * focus (prices to the nearest tick, quantities down to the step), using the rules endpoint;
 * the server stays authoritative. The slider sizes the order from the available balance, per
 * `lib/trade/orderMath.ts`: a Market Buy is sized and sent as a USDT amount (`quoteQuantity`).
 *
 * An order below the minimum order value is flagged and blocked before submit when the value is
 * certain (every limit-style order, Market Buy). A Market Sell's value depends on the server's
 * fill price, so it is only warned about. Server rejections show the server's message.
 *
 * Stop-limit sends `STOP_LOSS_LIMIT` when the stop is on the protective side of the last price
 * (a SELL stop below it, a BUY stop above it) and `TAKE_PROFIT_LIMIT` otherwise. Trailing sends
 * `trailingDelta` in basis points, typed as a percentage, with an optional activation price
 * (kept apart from the stop price) sent as `stopPrice`; without one it trails as a stop-loss
 * from now.
 */
export function OrderForm({
  side,
  tab,
  postOnly,
  trailing,
  symbol,
  baseAsset,
  quoteAsset,
  rules,
  rulesStatus,
  available,
  lastPrice,
  price,
  onPriceChange,
  client,
  onPlaced,
}: OrderFormProps) {
  const uid = useId();
  const [qty, setQty] = useState('');
  const [quote, setQuote] = useState('');
  const [stop, setStop] = useState('');
  const [activation, setActivation] = useState('');
  const [trailPct, setTrailPct] = useState('');
  const [pct, setPct] = useState(0);
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const draft = useDraftKey();

  const isBuy = side === 'BUY';
  const isMarket = tab === 'MARKET';
  const isStop = tab === 'STOP_LIMIT';
  const usesQuote = isMarket && isBuy;
  const trails = isStop && trailing;
  // The trigger field holds the stop price, or with Trailing on the optional activation price.
  // They are separate values, so switching Trailing on never turns a typed stop into an
  // activation price the user did not ask for (and switching it off brings the stop back).
  const trigger = trails ? activation : stop;
  const setTrigger = trails ? setActivation : setStop;

  const tick = rules?.tickSize ?? null;
  const step = rules?.stepSize ?? null;
  const maxFee = rules ? maxFeeRate(rules.makerFee, rules.takerFee) : '0';
  const tickDecimals = tick ? stepDecimals(tick) : 8;
  const qtyDecimals = step ? stepDecimals(step) : 8;

  // Stop-limit: which stop type, and the trailing distance and its bounds.
  const stopType = isStop
    ? trails && trigger === ''
      ? 'STOP_LOSS_LIMIT'
      : stopOrderType(side, trigger, lastPrice)
    : null;
  const trailBips = trails ? percentToBips(trailPct) : null;
  const bounds = trails && rules && stopType ? trailingBounds(rules, side, stopType) : null;
  const trailOut =
    trails &&
    trailPct !== '' &&
    (trailBips === null || (bounds !== null && (trailBips < bounds.min || trailBips > bounds.max)));

  const type: PaperOrderType | null = isMarket
    ? 'MARKET'
    : isStop
      ? stopType
      : postOnly
        ? 'LIMIT_MAKER'
        : 'LIMIT';

  // Value of the order for the minimum check and the Total line.
  const orderValue = usesQuote ? quote : isMarket ? notional(lastPrice, qty) : notional(price, qty);
  const below = belowMinNotional(orderValue, rules?.minNotional);
  // Market Sell fills at a price the server picks; its value here is only an estimate.
  const blocksSubmit = (below && !(isMarket && !isBuy)) || trailOut;

  const clearMessages = () => {
    setError(null);
    setNotice(null);
  };

  /** Where the thumb sits for the current inputs. */
  const pctFor = (next: { price?: string; qty?: string; quote?: string }) => {
    if (available === null) return 0;
    if (usesQuote) return percentOfBalance(next.quote ?? quote, available);
    if (isBuy) return percentOfBalance(buyReserve(next.price ?? price, next.qty ?? qty, maxFee), available);
    return percentOfBalance(next.qty ?? qty, available);
  };

  const onPriceInput = (raw: string) => {
    clearMessages();
    const v = clampInputDecimals(raw, tickDecimals);
    onPriceChange(v);
    setPct(pctFor({ price: v }));
  };

  const onQtyInput = (raw: string) => {
    clearMessages();
    const v = clampInputDecimals(raw, qtyDecimals);
    setQty(v);
    setPct(pctFor({ qty: v }));
  };

  const onQuoteInput = (raw: string) => {
    clearMessages();
    const v = clampInputDecimals(raw, QUOTE_DECIMALS);
    setQuote(v);
    setPct(pctFor({ quote: v }));
  };

  const onSlide = (next: number) => {
    clearMessages();
    setPct(next);
    if (available === null || !rules) return;
    if (usesQuote) {
      setQuote(next > 0 ? sliderQuoteBuy(available, next) : '');
      return;
    }
    const sized = isBuy
      ? sliderQuantityBuy({ freeQuote: available, pct: next, price, stepSize: rules.stepSize, maxFee })
      : sliderQuantitySell({ freeBase: available, pct: next, stepSize: rules.stepSize });
    if (sized !== null) setQty(next > 0 ? sized : '');
  };

  async function submit(event: React.FormEvent) {
    event.preventDefault();
    if (!client || submitting) return;

    const sentPrice = isMarket ? '' : snapPrice(price.trim(), tick);
    const sentStop = isStop && trigger.trim() ? snapPrice(trigger.trim(), tick) : '';
    const size = usesQuote ? quote.trim() : snapQuantity(qty.trim(), step);
    if (!isMarket) {
      if (!isPositiveDecimal(sentPrice)) return setError('Enter a limit price above zero.');
      if (sentPrice !== price) onPriceChange(sentPrice);
    }
    if (isStop) {
      if (sentStop && !isPositiveDecimal(sentStop)) {
        return setError(trails ? 'Enter an activation price above zero, or leave it empty.' : 'Enter a stop price above zero.');
      }
      if (!trails && !sentStop) return setError('Enter the stop price that triggers the order.');
      if (sentStop !== trigger) setTrigger(sentStop);
      if (trails && trailBips === null) return setError('Enter the trailing distance as a percentage.');
      if (!type) {
        return setError('Waiting for the last price, which decides stop-loss or take-profit.');
      }
    }
    if (!isPositiveDecimal(size)) {
      return setError(usesQuote ? 'Enter the USDT amount to spend.' : `Enter the ${baseAsset} amount.`);
    }
    if (!usesQuote && size !== qty) setQty(size);
    if (blocksSubmit || !type) return;

    const body: Omit<PlacePaperOrderRequest, 'clientOrderId'> = {
      symbol,
      side,
      type,
      ...(usesQuote ? { quoteQuantity: size } : { quantity: size }),
      ...(isMarket ? {} : { price: sentPrice }),
      ...(sentStop ? { stopPrice: sentStop } : {}),
      ...(trails && trailBips !== null ? { trailingDelta: trailBips } : {}),
    };
    const clientOrderId = draft.keyFor(body);

    setSubmitting(true);
    clearMessages();
    try {
      const result = await client.placeOrder({ ...body, clientOrderId });
      draft.clear();
      setNotice(describePlacement(result));
      setQty('');
      setQuote('');
      setPct(0);
      onPlaced();
    } catch (err) {
      setError(describePaperError(err));
    } finally {
      setSubmitting(false);
    }
  }

  const verb = isBuy ? 'Buy' : 'Sell';
  const availableText =
    available === null
      ? '—'
      : isBuy
        ? `${formatQuote(available)} ${quoteAsset}`
        : `${formatAtStep(available, step)} ${baseAsset}`;
  const total = usesQuote ? null : isMarket ? orderTotal(lastPrice, qty) : orderTotal(price, qty);
  const minHintId = `${uid}-min`;
  const minText = rules ? `Min order: ${formatQuote(rules.minNotional)} ${quoteAsset}` : null;

  return (
    <form onSubmit={submit} noValidate aria-label={`${verb} ${baseAsset}`} className="flex flex-col gap-2">
      <SummaryRow label="Available" value={availableText} />

      {isStop && (
        <TradeField
          label={trails ? 'Activation' : 'Stop'}
          unit={quoteAsset}
          value={trigger}
          onChange={(raw) => {
            clearMessages();
            setTrigger(clampInputDecimals(raw, tickDecimals));
          }}
          onBlur={() => trigger && setTrigger(snapPrice(trigger, tick))}
          placeholder={trails ? 'Optional' : '0.00'}
        />
      )}

      {trails && (
        <TradeField
          label="Trailing"
          unit="%"
          value={trailPct}
          onChange={(raw) => {
            clearMessages();
            setTrailPct(clampInputDecimals(raw, 2));
          }}
          placeholder={bounds ? `${bipsToPercent(bounds.min)}–${bipsToPercent(bounds.max)}` : '1.00'}
          invalid={trailOut}
        />
      )}

      {isMarket ? (
        <TradeField label="Price" unit={quoteAsset} value="" placeholder="Market price" disabled />
      ) : (
        <TradeField
          label={isStop ? 'Limit' : 'Price'}
          unit={quoteAsset}
          value={price}
          onChange={onPriceInput}
          onBlur={() => price && onPriceChange(snapPrice(price, tick))}
          placeholder="0.00"
        />
      )}

      {usesQuote ? (
        <TradeField
          label="Total"
          unit={quoteAsset}
          value={quote}
          onChange={onQuoteInput}
          placeholder={rules ? `Min ${formatQuote(rules.minNotional)}` : '0.00'}
          invalid={below}
          describedBy={minHintId}
        />
      ) : (
        <TradeField
          label="Amount"
          unit={baseAsset}
          value={qty}
          onChange={onQtyInput}
          onBlur={() => qty && setQty(snapQuantity(qty, step))}
          placeholder={step ? formatQuantity(step) : '0'}
        />
      )}

      <PercentSlider
        value={pct}
        onChange={onSlide}
        disabled={!rules || available === null || (isBuy && !isMarket && !price)}
        tone={isBuy ? 'bid' : 'ask'}
        label={`${verb} size as a share of available ${isBuy ? quoteAsset : baseAsset}`}
      />

      {!usesQuote && (
        <SummaryRow
          label={isMarket ? 'Est. total' : 'Total'}
          value={total ? `${isMarket ? '≈ ' : ''}${formatQuote(total)} ${quoteAsset}` : '—'}
          tone={below ? 'bad' : 'normal'}
        />
      )}

      {isStop && stopType && (trigger || trails) && (
        <FormNote>
          {`Places a ${ORDER_TYPE_LABEL[stopType].toLowerCase()}`}
          {trails && trailBips !== null ? ` trailing ${bipsToPercent(trailBips)}%` : ''}
          {lastPrice ? ` (last ${formatAtTick(lastPrice, tick)})` : ''}.
        </FormNote>
      )}
      {trailOut && bounds && (
        <FormNote tone="bad">
          {`Trailing must be ${bipsToPercent(bounds.min)}–${bipsToPercent(bounds.max)}% for this ${ORDER_TYPE_LABEL[stopType ?? 'STOP_LOSS_LIMIT'].toLowerCase()}.`}
        </FormNote>
      )}
      {isStop && <FormNote>{STOP_NOTE}</FormNote>}
      {tab === 'LIMIT' && postOnly && <FormNote>{POST_ONLY_NOTE}</FormNote>}

      <FormNote id={minHintId} tone={below ? (blocksSubmit ? 'bad' : 'warn') : 'dim'}>
        {rulesStatus === 'unavailable'
          ? `${symbol} cannot be paper traded.`
          : minText
            ? below && isMarket && !isBuy
              ? `${minText}. This sell may be below it at the fill price.`
              : minText
            : rulesStatus === 'loading'
              ? 'Loading trading rules…'
              : 'Trading rules unavailable; the server will check the order.'}
      </FormNote>

      <SubmitButton
        side={side}
        submitting={submitting}
        disabled={!client || submitting || blocksSubmit || rulesStatus === 'unavailable'}
        label={`${verb} ${baseAsset}`}
      />
      <FormMessages error={error} notice={notice} />
    </form>
  );
}

function isPositiveDecimal(value: string): boolean {
  return isDecimalInput(value) && isPositive(parseFixed(value)!);
}
