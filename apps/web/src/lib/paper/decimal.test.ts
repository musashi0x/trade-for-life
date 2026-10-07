import { describe, expect, it } from 'vitest';
import {
  decimalSign,
  formatDecimal,
  formatPrice,
  formatQuantity,
  formatQuote,
  isDecimalInput,
} from './decimal';

describe('formatDecimal', () => {
  it('groups thousands and pads to minFrac', () => {
    expect(formatQuote('10000')).toBe('10,000.00');
    expect(formatQuote('1234567.5')).toBe('1,234,567.50');
  });

  it('rounds half away from zero without going through a float', () => {
    expect(formatQuote('0.005')).toBe('0.01');
    expect(formatQuote('0.004999999')).toBe('0.00');
    expect(formatQuote('-0.005')).toBe('-0.01');
    expect(formatQuote('999.995')).toBe('1,000.00');
    // 2^53 + 1 is not representable as a double; a string path keeps it exact.
    expect(formatQuote('9007199254740993.10')).toBe('9,007,199,254,740,993.10');
  });

  it('shows a sign only when asked and never for zero', () => {
    expect(formatQuote('12.3', true)).toBe('+12.30');
    expect(formatQuote('-12.3', true)).toBe('-12.30');
    expect(formatQuote('0.00', true)).toBe('0.00');
    expect(formatQuote('-0.001', true)).toBe('0.00');
  });

  it('keeps small prices and trims trailing zeros', () => {
    expect(formatPrice('65000.00000000')).toBe('65,000.00');
    expect(formatPrice('0.00001234')).toBe('0.00001234');
    expect(formatQuantity('0.01000000')).toBe('0.01');
    expect(formatQuantity('2.00000000')).toBe('2');
  });

  it('handles maxFrac 0', () => {
    expect(formatDecimal('2.5', { maxFrac: 0 })).toBe('3');
    expect(formatDecimal('2.4', { maxFrac: 0 })).toBe('2');
  });

  it('returns unparsable input unchanged', () => {
    expect(formatQuote('1e-7')).toBe('1e-7');
    expect(formatQuote('abc')).toBe('abc');
  });
});

describe('decimalSign', () => {
  it('reads the sign from the string', () => {
    expect(decimalSign('1.5')).toBe(1);
    expect(decimalSign('-0.0001')).toBe(-1);
    expect(decimalSign('0.000')).toBe(0);
    expect(decimalSign('-0')).toBe(0);
    expect(decimalSign(null)).toBe(0);
  });
});

describe('isDecimalInput', () => {
  it('accepts plain non-negative decimals only', () => {
    for (const ok of ['1', '0.5', '.5', '2.', ' 3.25 ']) expect(isDecimalInput(ok)).toBe(true);
    for (const bad of ['', '-1', '1e3', '1,5', 'abc', '1.2.3', '.']) {
      expect(isDecimalInput(bad)).toBe(false);
    }
  });
});
