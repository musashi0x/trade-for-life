import { describe, expect, it } from 'vitest';
import {
  add,
  compareDecimal,
  divFloor,
  floorToStep,
  minDecimal,
  parseFixed,
  roundToStep,
  toFixedDigits,
  toPlain,
} from './fixed';
import {
  belowMinNotional,
  bipsToPercent,
  buyReserve,
  clampInputDecimals,
  maxFeeRate,
  maxPrice,
  notional,
  ocoPricesValid,
  orderTotal,
  percentOfBalance,
  percentToBips,
  sliderQuantityBuy,
  sliderQuantitySell,
  sliderQuoteBuy,
  snapPrice,
  snapQuantity,
  snapToDetent,
  stepDecimals,
  stopOrderType,
  trailingBounds,
} from './orderMath';

const f = (s: string) => parseFixed(s)!;

describe('fixed', () => {
  it('parses the shapes a user can type and rejects the rest', () => {
    expect(parseFixed('12')).toEqual({ coef: 12n, scale: 0 });
    expect(parseFixed('.5')).toEqual({ coef: 5n, scale: 1 });
    expect(parseFixed('2.')).toEqual({ coef: 2n, scale: 0 });
    expect(parseFixed('-0.25')).toEqual({ coef: -25n, scale: 2 });
    for (const bad of ['', '.', 'abc', '1e5', '1.2.3', '--1', ' ']) expect(parseFixed(bad)).toBeNull();
  });

  it('adds exactly where floats do not', () => {
    expect(toPlain(add(f('0.1'), f('0.2')))).toBe('0.3');
  });

  it('floors and rounds onto a step', () => {
    expect(toPlain(floorToStep(f('1.239'), f('0.01')))).toBe('1.23');
    expect(toPlain(floorToStep(f('1.24'), f('0.05')))).toBe('1.2');
    expect(toPlain(roundToStep(f('1.225'), f('0.05')))).toBe('1.25');
    expect(toPlain(roundToStep(f('1.224'), f('0.05')))).toBe('1.2');
    expect(toPlain(floorToStep(f('7'), f('1.00000000')))).toBe('7');
  });

  it('floors division toward negative infinity', () => {
    expect(toPlain(divFloor(f('10'), f('3'), 2))).toBe('3.33');
    expect(toPlain(divFloor(f('-10'), f('3'), 2))).toBe('-3.34');
    expect(() => divFloor(f('1'), f('0'), 2)).toThrow(RangeError);
  });

  it('prints a fixed number of digits, padding or flooring', () => {
    expect(toFixedDigits(f('1.5'), 3)).toBe('1.500');
    expect(toFixedDigits(f('1.5999'), 2)).toBe('1.59');
    expect(toFixedDigits(f('0'), 2)).toBe('0.00');
  });

  it('compares decimal strings by value, not by text', () => {
    expect(compareDecimal('100000', '99999.99')).toBe(1);
    expect(compareDecimal('5.0', '5')).toBe(0);
    expect(minDecimal('100000', '25000.50')).toBe('25000.50');
  });
});

describe('snapping', () => {
  it('rounds a price to the nearest tick and prints the tick decimals', () => {
    expect(snapPrice('101.234', '0.01000000')).toBe('101.23');
    expect(snapPrice('101.236', '0.01')).toBe('101.24');
    expect(snapPrice('101', '0.01')).toBe('101.00');
    expect(snapPrice('0.123', '0.05')).toBe('0.10');
  });

  it('floors a quantity to the step so it never grows', () => {
    expect(snapQuantity('0.123456', '0.00010000')).toBe('0.1234');
    expect(snapQuantity('12.9', '1.00000000')).toBe('12');
  });

  it('leaves input it cannot snap untouched', () => {
    expect(snapPrice('', '0.01')).toBe('');
    expect(snapPrice('abc', '0.01')).toBe('abc');
    expect(snapQuantity('1.5', null)).toBe('1.5');
    expect(snapQuantity('1.5', '0')).toBe('1.5');
  });

  it('trims fraction digits the grid cannot hold while typing', () => {
    expect(clampInputDecimals('1.234', 2)).toBe('1.23');
    expect(clampInputDecimals('1.', 2)).toBe('1.');
    expect(clampInputDecimals('12.9', 0)).toBe('12');
    expect(clampInputDecimals('12', 2)).toBe('12');
  });

  it('counts a step’s significant decimals', () => {
    expect(stepDecimals('0.01000000')).toBe(2);
    expect(stepDecimals('1.00000000')).toBe(0);
    expect(stepDecimals(null)).toBe(8);
  });
});

describe('slider sizing', () => {
  it('limit BUY at 50%: the largest step multiple whose cost plus max fee fits in 500 USDT', () => {
    // Spec scenario: 1000 free USDT, price 100.00, step 0.01, fee 0.1%.
    const qty = sliderQuantityBuy({
      freeQuote: '1000',
      pct: 50,
      price: '100.00',
      stepSize: '0.01',
      maxFee: '0.001',
    });
    expect(qty).toBe('4.99');
    // 4.99 fits, one more step does not.
    expect(compareDecimal(buyReserve('100.00', '4.99', '0.001'), '500')).toBeLessThanOrEqual(0);
    expect(compareDecimal(buyReserve('100.00', '5.00', '0.001'), '500')).toBe(1);
  });

  it('limit BUY needs a positive price', () => {
    const base = { freeQuote: '1000', pct: 50, stepSize: '0.01', maxFee: '0.001' };
    expect(sliderQuantityBuy({ ...base, price: '' })).toBeNull();
    expect(sliderQuantityBuy({ ...base, price: '0' })).toBeNull();
  });

  it('market BUY sends free × pct as the quote amount, floored to cents', () => {
    expect(sliderQuoteBuy('1000', 25)).toBe('250.00');
    expect(sliderQuoteBuy('1000.12345678', 50)).toBe('500.06');
    expect(sliderQuoteBuy('1000', 100)).toBe('1000.00');
  });

  it('SELL sizes from the free base balance', () => {
    expect(sliderQuantitySell({ freeBase: '0.12345', pct: 100, stepSize: '0.0001' })).toBe('0.1234');
    expect(sliderQuantitySell({ freeBase: '3', pct: 50, stepSize: '1' })).toBe('1');
  });

  it('clamps the percentage to 0–100', () => {
    expect(sliderQuoteBuy('1000', 150)).toBe('1000.00');
    expect(sliderQuoteBuy('1000', -5)).toBe('0.00');
  });

  it('budgets for the larger fee rate', () => {
    expect(maxFeeRate('0.001', '0.0015')).toBe('0.0015');
    expect(maxFeeRate('0.002', '0.001')).toBe('0.002');
  });

  it('places the thumb from a typed size', () => {
    expect(percentOfBalance('250', '1000')).toBe(25);
    expect(percentOfBalance('2000', '1000')).toBe(100);
    expect(percentOfBalance('', '1000')).toBe(0);
    expect(percentOfBalance('5', '0')).toBe(0);
  });

  it('pulls a released thumb onto a nearby detent', () => {
    expect(snapToDetent(49)).toBe(50);
    expect(snapToDetent(73.4)).toBe(75);
    expect(snapToDetent(60.4)).toBe(60);
    expect(snapToDetent(1)).toBe(0);
  });
});

describe('totals and the minimum order', () => {
  it('prices an order exactly', () => {
    expect(orderTotal('101.20', '0.3')).toBe('30.36');
    expect(notional('0.1', '0.3')).toBe('0.03');
    expect(orderTotal('', '1')).toBeNull();
  });

  it('flags a market BUY of 1 USDT when the minimum is 5', () => {
    expect(belowMinNotional('1', '5.00000000')).toBe(true);
    expect(belowMinNotional('5', '5.00000000')).toBe(false);
  });

  it('does not flag an empty or zero draft', () => {
    expect(belowMinNotional(null, '5')).toBe(false);
    expect(belowMinNotional('0', '5')).toBe(false);
    expect(belowMinNotional('1', null)).toBe(false);
  });
});

describe('stop-limit type choice', () => {
  it('sends a SELL stop below the last price as STOP_LOSS_LIMIT', () => {
    // Spec scenario: Sell Stop-limit with stop 95.00 while the last price is 100.00.
    expect(stopOrderType('SELL', '95.00', '100.00')).toBe('STOP_LOSS_LIMIT');
    expect(stopOrderType('SELL', '105.00', '100.00')).toBe('TAKE_PROFIT_LIMIT');
  });

  it('sends a BUY stop above the last price as STOP_LOSS_LIMIT', () => {
    expect(stopOrderType('BUY', '105', '100')).toBe('STOP_LOSS_LIMIT');
    expect(stopOrderType('BUY', '95', '100')).toBe('TAKE_PROFIT_LIMIT');
  });

  it('cannot choose without both prices', () => {
    expect(stopOrderType('SELL', '', '100')).toBeNull();
    expect(stopOrderType('SELL', '95', null)).toBeNull();
  });
});

describe('trailing', () => {
  const rules = {
    minTrailingAboveDelta: 10,
    maxTrailingAboveDelta: 2000,
    minTrailingBelowDelta: 20,
    maxTrailingBelowDelta: 1500,
  };

  it('uses the above bounds for SL BUY and TP SELL, below for SL SELL and TP BUY', () => {
    expect(trailingBounds(rules, 'BUY', 'STOP_LOSS_LIMIT')).toEqual({ min: 10, max: 2000 });
    expect(trailingBounds(rules, 'SELL', 'TAKE_PROFIT_LIMIT')).toEqual({ min: 10, max: 2000 });
    expect(trailingBounds(rules, 'SELL', 'STOP_LOSS_LIMIT')).toEqual({ min: 20, max: 1500 });
    expect(trailingBounds(rules, 'BUY', 'TAKE_PROFIT_LIMIT')).toEqual({ min: 20, max: 1500 });
  });

  it('converts percentages to whole basis points and back', () => {
    expect(percentToBips('1.25')).toBe(125);
    expect(percentToBips('0.1')).toBe(10);
    expect(percentToBips('20')).toBe(2000);
    expect(percentToBips('1.255')).toBeNull();
    expect(percentToBips('0')).toBeNull();
    expect(bipsToPercent(125)).toBe('1.25');
    expect(bipsToPercent(10)).toBe('0.10');
  });
});

describe('OCO prices', () => {
  it('requires SELL limit > last > stop and BUY limit < last < stop, strictly', () => {
    expect(ocoPricesValid('SELL', '110', '90', '100')).toBe(true);
    expect(ocoPricesValid('SELL', '100', '90', '100')).toBe(false);
    expect(ocoPricesValid('BUY', '90', '110', '100')).toBe(true);
    expect(ocoPricesValid('BUY', '90', '100', '100')).toBe(false);
    expect(ocoPricesValid('BUY', '', '110', '100')).toBeNull();
  });

  it('picks the higher leg price for sizing a BUY', () => {
    expect(maxPrice('101.5', '99')).toBe('101.5');
    expect(maxPrice('', '99')).toBe('99');
    expect(maxPrice(null, null)).toBeNull();
  });
});
