import { describe, expect, it } from 'vitest';
import type { PaperFuturesRules } from '@trade-for-life/contracts';
import {
  clampLeverage,
  formatCountdown,
  formatFundingRate,
  formatSignedPercent,
  marginCost,
  maxOpenQuantity,
  quantityStep,
} from './display';

describe('futures display helpers', () => {
  it('formats a funding countdown and never goes negative', () => {
    expect(formatCountdown(4_800_000)).toBe('01:20:00');
    expect(formatCountdown(59_999)).toBe('00:00:59');
    expect(formatCountdown(-5)).toBe('00:00:00');
  });

  it('formats funding rates and signed percents', () => {
    expect(formatFundingRate('0.0001')).toBe('0.0100%');
    expect(formatFundingRate('-0.00003359')).toBe('-0.0034%');
    expect(formatFundingRate(null)).toBe('—');
    expect(formatSignedPercent('0.25')).toBe('+25.00%');
    expect(formatSignedPercent('-0.1234')).toBe('-12.34%');
  });

  it('estimates margin as notional over leverage, floored to cents', () => {
    expect(marginCost('0.1', '60000', 10)).toBe('600.00');
    expect(marginCost('0.003', '60001', 7)).toBe('25.71');
    expect(marginCost('', '60000', 10)).toBeNull();
    expect(marginCost('0.1', null, 10)).toBeNull();
  });

  it('uses the market lot for anything but a limit', () => {
    const rules = { stepSize: '0.001', marketStepSize: '0.01' } as PaperFuturesRules;
    expect(quantityStep('LIMIT', rules)).toBe('0.001');
    expect(quantityStep('STOP_MARKET', rules)).toBe('0.01');
    expect(quantityStep('MARKET', null)).toBeNull();
  });

  it('clamps leverage into the symbol range', () => {
    expect(clampLeverage(0, 125)).toBe(1);
    expect(clampLeverage(200, 125)).toBe(125);
    expect(clampLeverage(Number.NaN, 20)).toBe(1);
    expect(clampLeverage(12.4, 20)).toBe(12);
  });

  it('sizes the largest opening quantity on the step', () => {
    // 1000 × 10 ÷ 84000 = 0.11904… → 0.119
    expect(maxOpenQuantity({ available: '1000', price: '84000', leverage: 10, step: '0.001' })).toBe('0.119');
    // half of it: 0.05952… → 0.059
    expect(maxOpenQuantity({ available: '1000', price: '84000', leverage: 10, step: '0.001', pct: 50 })).toBe('0.059');
    expect(maxOpenQuantity({ available: '0', price: '84000', leverage: 10, step: '0.001' })).toBe('0.000');
    expect(maxOpenQuantity({ available: '1000', price: null, leverage: 10, step: '0.001' })).toBeNull();
    expect(maxOpenQuantity({ available: '1000', price: '2.5', leverage: 3, step: '1' })).toBe('1200');
  });
});
