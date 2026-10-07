'use client';

import { useId, useState } from 'react';
import type { PaperSide, PaperSymbolRules, PlacePaperOcoRequest } from '@trade-for-life/contracts';
import type { SymbolRulesStatus } from '@/hooks/useSymbolRules';
import type { PaperClient } from '@/lib/api/paperClient';
import { formatQuantity, formatQuote, isDecimalInput } from '@/lib/paper/decimal';
import { describePaperError } from '@/lib/paper/errors';
import { formatAtStep, formatAtTick } from '@/lib/trade/display';
import { isPositive, parseFixed } from '@/lib/trade/fixed';
import {
  belowMinNotional,
  buyReserve,
  clampInputDecimals,
  maxFeeRate,
  maxPrice,
  notional,
  ocoPricesValid,
  percentOfBalance,
  sliderQuantityBuy,
  sliderQuantitySell,
  snapPrice,
  snapQuantity,
  stepDecimals,
} from '@/lib/trade/orderMath';
import {
  FormMessages,
  FormNote,
  STOP_NOTE,
  SubmitButton,
  SummaryRow,
  describeOco,
  useDraftKey,
} from './formParts';
import { PercentSlider } from './PercentSlider';
import { TradeField } from './TradeField';

/**
 * One side's OCO form: a post-only limit leg (`price`) and a stop-limit leg (`stopPrice`,
 * `stopLimitPrice`) sharing one quantity. When either leg executes the other expires.
 *
 * The prices must straddle the market strictly (SELL: limit > last > stop; BUY: limit < last <
 * stop). The form shows that rule against the last price it knows and warns when the draft breaks
 * it, but does not block: the server checks against its own 1-second sample, which can differ.
 * Both legs must clear the minimum order value, and that is blocked before submit.
 */
export function OcoForm({
  side,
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
}: {
  side: PaperSide;
  symbol: string;
  baseAsset: string;
  quoteAsset: string;
  rules: PaperSymbolRules | null;
  rulesStatus: SymbolRulesStatus;
  available: string | null;
  lastPrice: string | null;
  price: string;
  onPriceChange: (price: string) => void;
  client: PaperClient | null;
  onPlaced: () => void;
}) {
  const uid = useId();
  const [qty, setQty] = useState('');
  const [stop, setStop] = useState('');
  const [stopLimit, setStopLimit] = useState('');
  const [pct, setPct] = useState(0);
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const draft = useDraftKey();

  const isBuy = side === 'BUY';
  const tick = rules?.tickSize ?? null;
  const step = rules?.stepSize ?? null;
  const maxFee = rules ? maxFeeRate(rules.makerFee, rules.takerFee) : '0';
  const tickDecimals = tick ? stepDecimals(tick) : 8;
  const qtyDecimals = step ? stepDecimals(step) : 8;
  // A BUY list reserves for its dearer leg, so the slider sizes by the higher price.
  const sizingPrice = isBuy ? (maxPrice(price, stopLimit) ?? '') : price;

  const belowLimitLeg = belowMinNotional(notional(price, qty), rules?.minNotional);
  const belowStopLeg = belowMinNotional(notional(stopLimit, qty), rules?.minNotional);
  const below = belowLimitLeg || belowStopLeg;
  const straddles = ocoPricesValid(side, price, stop, lastPrice);

  const clearMessages = () => {
    setError(null);
    setNotice(null);
  };
  const pctFor = (next: { qty?: string; sizing?: string }) => {
    if (available === null) return 0;
    if (isBuy) {
      return percentOfBalance(buyReserve(next.sizing ?? sizingPrice, next.qty ?? qty, maxFee), available);
    }
    return percentOfBalance(next.qty ?? qty, available);
  };
  const priceInput = (setter: (v: string) => void) => (raw: string) => {
    clearMessages();
    setter(clampInputDecimals(raw, tickDecimals));
  };

  const onSlide = (next: number) => {
    clearMessages();
    setPct(next);
    if (available === null || !rules) return;
    const sized = isBuy
      ? sliderQuantityBuy({ freeQuote: available, pct: next, price: sizingPrice, stepSize: rules.stepSize, maxFee })
      : sliderQuantitySell({ freeBase: available, pct: next, stepSize: rules.stepSize });
    if (sized !== null) setQty(next > 0 ? sized : '');
  };

  async function submit(event: React.FormEvent) {
    event.preventDefault();
    if (!client || submitting) return;
    const p = snapPrice(price.trim(), tick);
    const s = snapPrice(stop.trim(), tick);
    const sl = snapPrice(stopLimit.trim(), tick);
    const q = snapQuantity(qty.trim(), step);
    if (!positive(p)) return setError('Enter the limit price above zero.');
    if (!positive(s)) return setError('Enter the stop price above zero.');
    if (!positive(sl)) return setError('Enter the stop-limit price above zero.');
    if (!positive(q)) return setError(`Enter the ${baseAsset} amount.`);
    if (p !== price) onPriceChange(p);
    if (s !== stop) setStop(s);
    if (sl !== stopLimit) setStopLimit(sl);
    if (q !== qty) setQty(q);
    if (below) return;

    const body: Omit<PlacePaperOcoRequest, 'listClientOrderId'> = {
      symbol,
      side,
      quantity: q,
      price: p,
      stopPrice: s,
      stopLimitPrice: sl,
    };
    const listClientOrderId = draft.keyFor(body);

    setSubmitting(true);
    clearMessages();
    try {
      const list = await client.placeOco({ ...body, listClientOrderId });
      draft.clear();
      setNotice(describeOco(list));
      setQty('');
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
  const last = lastPrice ? formatAtTick(lastPrice, tick) : null;
  const rule = isBuy
    ? `Limit below${last ? ` ${last}` : ' the last price'}, stop above it.`
    : `Limit above${last ? ` ${last}` : ' the last price'}, stop below it.`;
  const minHintId = `${uid}-min`;

  return (
    <form onSubmit={submit} noValidate aria-label={`${verb} ${baseAsset} OCO`} className="flex flex-col gap-2">
      <SummaryRow label="Available" value={availableText} />
      <TradeField
        label="Limit"
        unit={quoteAsset}
        value={price}
        onChange={(raw) => {
          const v = clampInputDecimals(raw, tickDecimals);
          clearMessages();
          onPriceChange(v);
          if (isBuy) setPct(pctFor({ sizing: maxPrice(v, stopLimit) ?? '' }));
        }}
        onBlur={() => price && onPriceChange(snapPrice(price, tick))}
        placeholder="0.00"
      />
      <TradeField
        label="Stop"
        unit={quoteAsset}
        value={stop}
        onChange={priceInput(setStop)}
        onBlur={() => stop && setStop(snapPrice(stop, tick))}
        placeholder="0.00"
        invalid={straddles === false}
      />
      <TradeField
        label="Stop limit"
        unit={quoteAsset}
        value={stopLimit}
        onChange={(raw) => {
          const v = clampInputDecimals(raw, tickDecimals);
          clearMessages();
          setStopLimit(v);
          if (isBuy) setPct(pctFor({ sizing: maxPrice(price, v) ?? '' }));
        }}
        onBlur={() => stopLimit && setStopLimit(snapPrice(stopLimit, tick))}
        placeholder="0.00"
      />
      <TradeField
        label="Amount"
        unit={baseAsset}
        value={qty}
        onChange={(raw) => {
          const v = clampInputDecimals(raw, qtyDecimals);
          clearMessages();
          setQty(v);
          setPct(pctFor({ qty: v }));
        }}
        onBlur={() => qty && setQty(snapQuantity(qty, step))}
        placeholder={step ? formatQuantity(step) : '0'}
      />
      <PercentSlider
        value={pct}
        onChange={onSlide}
        disabled={!rules || available === null || (isBuy && !sizingPrice)}
        tone={isBuy ? 'bid' : 'ask'}
        label={`${verb} OCO size as a share of available ${isBuy ? quoteAsset : baseAsset}`}
      />

      <FormNote tone={straddles === false ? 'bad' : 'dim'}>{rule}</FormNote>
      <FormNote>{STOP_NOTE}</FormNote>
      <FormNote id={minHintId} tone={below ? 'bad' : 'dim'}>
        {rulesStatus === 'unavailable'
          ? `${symbol} cannot be paper traded.`
          : rules
            ? `Min order: ${formatQuote(rules.minNotional)} ${quoteAsset} per leg`
            : rulesStatus === 'loading'
              ? 'Loading trading rules…'
              : 'Trading rules unavailable; the server will check the order.'}
      </FormNote>

      <SubmitButton
        side={side}
        submitting={submitting}
        disabled={!client || submitting || below || rulesStatus === 'unavailable'}
        label={`${verb} ${baseAsset} OCO`}
      />
      <FormMessages error={error} notice={notice} />
    </form>
  );
}

function positive(value: string): boolean {
  return isDecimalInput(value) && isPositive(parseFixed(value)!);
}
