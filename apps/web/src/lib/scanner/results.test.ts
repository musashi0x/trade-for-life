import { describe, expect, it } from 'vitest';
import {
  binanceUrl,
  buildScanResult,
  filterResults,
  hasFormingTimeframe,
  isAllInsufficientHistory,
  sortResults,
  tradingViewUrl,
} from './results';
import type {
  MtfConfirmation,
  ScanResult,
  SymbolInfo,
  Timeframe,
  TimeframeAnalysis,
  TrendState,
} from '@/types';

function info(symbol = 'BTCUSDT', quoteVolume24h = 1_000_000): SymbolInfo {
  return {
    symbol,
    baseAsset: symbol.replace('USDT', ''),
    quoteAsset: 'USDT',
    quoteVolume24h,
    lastPrice: 100,
    priceChangePercent24h: 2,
  };
}

function analysis(
  timeframe: Timeframe,
  state: TrendState,
  candlesSinceAlignment = 0,
  options: { insufficient?: boolean } = {},
): TimeframeAnalysis {
  const direction = state === 'NEUTRAL' ? null : state.endsWith('UP') ? 'UP' : 'DOWN';

  return {
    timeframe,
    state,
    emaValues: [104, 103, 102, 101, 100],
    alignment: {
      direction,
      candlesSinceAlignment,
      alignedSinceCloseTime: direction === null ? null : 1_000,
      saturated: false,
    },
    crossedOnLastCandle: false,
    emaDistance: 0.01,
    inTouchBand: false,
    lastClose: 101,
    lastCandleOpenTime: 500,
    insufficientHistory: options.insufficient ?? false,
  };
}

function mtf(direction: 'UP' | 'DOWN', timeframes: Timeframe[]): MtfConfirmation {
  return { direction, timeframes, freshestCandlesSinceAlignment: 1 };
}

describe('buildScanResult', () => {
  it('lists only forming timeframes, freshest alignment first', () => {
    const result = buildScanResult(
      info(),
      {
        '5m': analysis('5m', 'FORMING_UP', 4),
        '1h': analysis('1h', 'FORMING_UP', 1),
        '4h': analysis('4h', 'ESTABLISHED_UP', 40),
        '1d': analysis('1d', 'NEUTRAL'),
      },
      123,
    );

    expect(result.formingTimeframes).toEqual(['1h', '5m']);
    expect(result.freshestCandlesSinceAlignment).toBe(1);
  });

  it('breaks a freshness tie in favour of the longer timeframe', () => {
    const result = buildScanResult(
      info(),
      { '15m': analysis('15m', 'FORMING_UP', 2), '4h': analysis('4h', 'FORMING_UP', 2) },
      123,
    );

    expect(result.formingTimeframes).toEqual(['4h', '15m']);
  });

  it('reports no forming timeframes when nothing qualifies', () => {
    const result = buildScanResult(info(), { '1h': analysis('1h', 'ESTABLISHED_DOWN', 30) }, 1);

    expect(result.formingTimeframes).toEqual([]);
    expect(result.freshestCandlesSinceAlignment).toBeNull();
    expect(hasFormingTimeframe(result)).toBe(false);
  });

  it('mixes directions on one row', () => {
    const result = buildScanResult(
      info(),
      { '15m': analysis('15m', 'FORMING_DOWN', 1), '4h': analysis('4h', 'FORMING_UP', 3) },
      1,
    );

    expect(result.formingTimeframes).toEqual(['15m', '4h']);
  });
});

describe('filterResults', () => {
  const rows: ScanResult[] = [
    buildScanResult(info('BTCUSDT'), { '1h': analysis('1h', 'FORMING_UP', 1) }, 1),
    buildScanResult(info('ETHUSDT'), { '4h': analysis('4h', 'FORMING_DOWN', 2) }, 1),
    buildScanResult(
      info('SOLUSDT'),
      { '1h': analysis('1h', 'FORMING_DOWN', 3), '4h': analysis('4h', 'FORMING_UP', 4) },
      1,
    ),
  ];

  it('filters by timeframe', () => {
    expect(filterResults(rows, { timeframe: '4h' }).map((r) => r.symbol)).toEqual([
      'ETHUSDT',
      'SOLUSDT',
    ]);
  });

  it('filters by direction', () => {
    expect(filterResults(rows, { direction: 'UP' }).map((r) => r.symbol)).toEqual([
      'BTCUSDT',
      'SOLUSDT',
    ]);
  });

  it('combines timeframe and direction', () => {
    expect(filterResults(rows, { timeframe: '1h', direction: 'DOWN' }).map((r) => r.symbol)).toEqual(
      ['SOLUSDT'],
    );
  });

  it('filters by symbol search', () => {
    expect(filterResults(rows, { search: 'eth' }).map((r) => r.symbol)).toEqual(['ETHUSDT']);
  });

  it('returns everything when no filter is set', () => {
    expect(filterResults(rows, {})).toHaveLength(3);
  });

  it('isolates multi-timeframe confirmed symbols', () => {
    const confirmed = buildScanResult(
      info('ADAUSDT'),
      { '1h': analysis('1h', 'FORMING_UP', 1), '4h': analysis('4h', 'ESTABLISHED_UP', 20) },
      1,
      mtf('UP', ['1h', '4h']),
    );

    expect(filterResults([...rows, confirmed], { mtfOnly: true }).map((r) => r.symbol)).toEqual([
      'ADAUSDT',
    ]);
  });
});

describe('isAllInsufficientHistory', () => {
  it('is true only when every timeframe lacked history', () => {
    expect(
      isAllInsufficientHistory({
        '1h': analysis('1h', 'NEUTRAL', 0, { insufficient: true }),
        '4h': analysis('4h', 'NEUTRAL', 0, { insufficient: true }),
      }),
    ).toBe(true);
  });

  it('is false when at least one timeframe was classified', () => {
    expect(
      isAllInsufficientHistory({
        '1h': analysis('1h', 'NEUTRAL', 0, { insufficient: true }),
        '4h': analysis('4h', 'NEUTRAL'),
      }),
    ).toBe(false);
  });

  it('is false for an empty analysis map', () => {
    expect(isAllInsufficientHistory({})).toBe(false);
  });
});

describe('sortResults', () => {
  const rows: ScanResult[] = [
    buildScanResult(info('AAAUSDT', 100), { '1h': analysis('1h', 'FORMING_UP', 5) }, 1),
    buildScanResult(info('BBBUSDT', 900), { '1h': analysis('1h', 'FORMING_UP', 1) }, 1),
    buildScanResult(info('CCCUSDT', 500), { '1h': analysis('1h', 'FORMING_UP', 5) }, 1),
  ];

  it('defaults to freshest alignment first', () => {
    expect(sortResults(rows, 'recency').map((r) => r.symbol)).toEqual([
      'BBBUSDT',
      'CCCUSDT',
      'AAAUSDT',
    ]);
  });

  it('breaks a freshness tie on volume', () => {
    const sorted = sortResults(rows, 'recency');
    expect(sorted[1]!.symbol).toBe('CCCUSDT');
    expect(sorted[2]!.symbol).toBe('AAAUSDT');
  });

  it('sorts by descending volume on demand', () => {
    expect(sortResults(rows, 'volume').map((r) => r.symbol)).toEqual([
      'BBBUSDT',
      'CCCUSDT',
      'AAAUSDT',
    ]);
  });

  it('does not mutate the input array', () => {
    const original = rows.map((r) => r.symbol);
    sortResults(rows, 'volume');
    expect(rows.map((r) => r.symbol)).toEqual(original);
  });
});

describe('chart links', () => {
  it('builds a TradingView link at the right interval', () => {
    expect(tradingViewUrl('BTCUSDT', '4h')).toBe(
      'https://www.tradingview.com/chart/?symbol=BINANCE:BTCUSDT&interval=240',
    );
  });

  it('maps every timeframe to its TradingView code', () => {
    expect(tradingViewUrl('X', '5m')).toContain('interval=5');
    expect(tradingViewUrl('X', '15m')).toContain('interval=15');
    expect(tradingViewUrl('X', '1h')).toContain('interval=60');
    expect(tradingViewUrl('X', '1d')).toContain('interval=1D');
  });

  it('builds a Binance trade link', () => {
    expect(binanceUrl('BTC', 'USDT')).toBe('https://www.binance.com/en/trade/BTC_USDT');
  });
});
