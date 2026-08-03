import { describe, expect, it } from 'vitest';
import {
  buildUniverse,
  isEligibleSymbol,
  isLeveragedToken,
  parseKlines,
  type RawKline,
} from './client';

function exchangeSymbol(overrides: Partial<Parameters<typeof isEligibleSymbol>[0]> = {}) {
  return {
    symbol: 'BTCUSDT',
    status: 'TRADING',
    baseAsset: 'BTC',
    quoteAsset: 'USDT',
    isSpotTradingAllowed: true,
    ...overrides,
  };
}

function ticker(symbol: string, quoteVolume: string) {
  return { symbol, lastPrice: '100', priceChangePercent: '1.5', quoteVolume };
}

describe('isLeveragedToken', () => {
  const listed = new Set(['BTC', 'ETH', 'JUP', 'SUPER', 'DOT']);

  it('flags UP/DOWN/BULL/BEAR tokens whose underlying is listed', () => {
    expect(isLeveragedToken('BTCUP', listed)).toBe(true);
    expect(isLeveragedToken('BTCDOWN', listed)).toBe(true);
    expect(isLeveragedToken('ETHBULL', listed)).toBe(true);
    expect(isLeveragedToken('ETHBEAR', listed)).toBe(true);
  });

  it('does not flag ordinary assets', () => {
    expect(isLeveragedToken('BTC', listed)).toBe(false);
    expect(isLeveragedToken('DOT', listed)).toBe(false);
  });

  it('does not flag a real asset that merely ends in a suffix', () => {
    // JUP and SUPER end in "UP" and "SUPER"/"UP" respectively but are ordinary assets:
    // stripping the suffix leaves "J" and "SUPE", neither of which is listed.
    expect(isLeveragedToken('JUP', listed)).toBe(false);
    expect(isLeveragedToken('SUPER', listed)).toBe(false);
  });

  it('does not flag an asset whose whole name is a suffix', () => {
    expect(isLeveragedToken('UP', listed)).toBe(false);
  });

  it('falls back to a plain suffix match when no asset list is supplied', () => {
    expect(isLeveragedToken('BTCUP')).toBe(true);
  });
});

describe('isEligibleSymbol', () => {
  it('accepts a trading USDT spot pair', () => {
    expect(isEligibleSymbol(exchangeSymbol())).toBe(true);
  });

  it('rejects a non-USDT quote', () => {
    expect(isEligibleSymbol(exchangeSymbol({ quoteAsset: 'BTC' }))).toBe(false);
  });

  it('rejects a halted pair', () => {
    expect(isEligibleSymbol(exchangeSymbol({ status: 'BREAK' }))).toBe(false);
  });

  it('rejects a pair with spot trading disabled', () => {
    expect(isEligibleSymbol(exchangeSymbol({ isSpotTradingAllowed: false }))).toBe(false);
  });

  it('rejects a leveraged token', () => {
    expect(
      isEligibleSymbol(exchangeSymbol({ symbol: 'BTCUPUSDT', baseAsset: 'BTCUP' }), new Set(['BTC'])),
    ).toBe(false);
  });
});

describe('buildUniverse', () => {
  const symbols = [
    exchangeSymbol(),
    exchangeSymbol({ symbol: 'ETHUSDT', baseAsset: 'ETH' }),
    exchangeSymbol({ symbol: 'DUSTUSDT', baseAsset: 'DUST' }),
    exchangeSymbol({ symbol: 'BTCUPUSDT', baseAsset: 'BTCUP' }),
    exchangeSymbol({ symbol: 'JUPUSDT', baseAsset: 'JUP' }),
    exchangeSymbol({ symbol: 'ETHBTC', baseAsset: 'ETH', quoteAsset: 'BTC' }),
  ];
  const tickers = [
    ticker('BTCUSDT', '900000000'),
    ticker('ETHUSDT', '400000000'),
    ticker('DUSTUSDT', '1000'),
    ticker('BTCUPUSDT', '50000000'),
    ticker('JUPUSDT', '200000000'),
    ticker('ETHBTC', '80000000'),
  ];

  it('keeps only eligible pairs above the volume floor', () => {
    const universe = buildUniverse(symbols, tickers, { minQuoteVolume24h: 5_000_000 });
    expect(universe.map((s) => s.symbol)).toEqual(['BTCUSDT', 'ETHUSDT', 'JUPUSDT']);
  });

  it('sorts by descending 24h quote volume', () => {
    const universe = buildUniverse(symbols, tickers, { minQuoteVolume24h: 0 });
    const volumes = universe.map((s) => s.quoteVolume24h);
    expect(volumes).toEqual([...volumes].sort((a, b) => b - a));
  });

  it('drops a symbol with no matching ticker', () => {
    const universe = buildUniverse(symbols, [ticker('BTCUSDT', '900000000')], {
      minQuoteVolume24h: 0,
    });
    expect(universe.map((s) => s.symbol)).toEqual(['BTCUSDT']);
  });

  it('drops a symbol whose volume is not a finite number', () => {
    const universe = buildUniverse([exchangeSymbol()], [ticker('BTCUSDT', 'not-a-number')], {
      minQuoteVolume24h: 0,
    });
    expect(universe).toEqual([]);
  });
});

describe('parseKlines', () => {
  const raw: RawKline[] = [
    [1_000, '1', '2', '0.5', '1.5', '10', 1_999],
    [2_000, '1.5', '2.5', '1', '2', '11', 2_999],
    [3_000, '2', '3', '1.5', '2.5', '12', 3_999],
  ];

  it('drops the still-open final candle', () => {
    // now sits inside the last candle, so that candle has not closed yet.
    const candles = parseKlines([...raw], 3_500);
    expect(candles).toHaveLength(2);
    expect(candles[candles.length - 1]!.closeTime).toBe(2_999);
  });

  it('keeps every candle when all have closed', () => {
    const candles = parseKlines([...raw], 5_000);
    expect(candles).toHaveLength(3);
  });

  it('parses string fields into numbers', () => {
    const [first] = parseKlines([...raw], 5_000);
    expect(first).toEqual({
      openTime: 1_000,
      open: 1,
      high: 2,
      low: 0.5,
      close: 1.5,
      volume: 10,
      closeTime: 1_999,
    });
  });

  it('preserves oldest-to-newest ordering', () => {
    const candles = parseKlines([...raw], 5_000);
    expect(candles.map((c) => c.openTime)).toEqual([1_000, 2_000, 3_000]);
  });
});
