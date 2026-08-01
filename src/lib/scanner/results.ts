import type { ScanResult, SymbolInfo, Timeframe, TimeframeAnalysis } from '@/types';
import { TIMEFRAME_META, byDurationDesc } from '@/lib/timeframes';
import { isForming } from '@/lib/indicators/trend';

/**
 * Assembles a screener row. `formingTimeframes` is ordered freshest-cross-first so the
 * UI can badge the most recent formation without re-sorting, and
 * `freshestCandlesSinceCross` is the default sort key for the whole table.
 */
export function buildScanResult(
  info: SymbolInfo,
  analyses: Partial<Record<Timeframe, TimeframeAnalysis>>,
  updatedAt: number,
): ScanResult {
  const forming = (Object.values(analyses) as TimeframeAnalysis[])
    .filter((a) => isForming(a.state))
    .sort((a, b) => {
      const aSince = a.cross?.candlesSinceCross ?? Number.MAX_SAFE_INTEGER;
      const bSince = b.cross?.candlesSinceCross ?? Number.MAX_SAFE_INTEGER;
      if (aSince !== bSince) return aSince - bSince;
      // Tie-break on the longer timeframe, which carries more weight for a trader.
      return byDurationDesc(a.timeframe, b.timeframe);
    });

  const freshest = forming[0]?.cross?.candlesSinceCross ?? null;

  return {
    symbol: info.symbol,
    baseAsset: info.baseAsset,
    quoteAsset: info.quoteAsset,
    lastPrice: info.lastPrice,
    priceChangePercent24h: info.priceChangePercent24h,
    quoteVolume24h: info.quoteVolume24h,
    analyses,
    formingTimeframes: forming.map((a) => a.timeframe),
    freshestCandlesSinceCross: freshest,
    updatedAt,
  };
}

export function hasFormingTimeframe(result: ScanResult): boolean {
  return result.formingTimeframes.length > 0;
}

export type SortKey = 'recency' | 'volume' | 'change';

export interface ResultFilter {
  timeframe?: Timeframe;
  direction?: 'UP' | 'DOWN';
  search?: string;
}

export function filterResults(results: readonly ScanResult[], filter: ResultFilter): ScanResult[] {
  const search = filter.search?.trim().toUpperCase();

  return results.filter((result) => {
    if (search && !result.symbol.includes(search)) return false;

    let candidates = result.formingTimeframes;

    if (filter.timeframe) {
      candidates = candidates.filter((tf) => tf === filter.timeframe);
    }

    if (filter.direction) {
      const wanted = filter.direction === 'UP' ? 'FORMING_UP' : 'FORMING_DOWN';
      candidates = candidates.filter((tf) => result.analyses[tf]?.state === wanted);
    }

    return candidates.length > 0;
  });
}

export function sortResults(results: readonly ScanResult[], key: SortKey): ScanResult[] {
  const sorted = [...results];

  switch (key) {
    case 'volume':
      return sorted.sort((a, b) => b.quoteVolume24h - a.quoteVolume24h);
    case 'change':
      return sorted.sort((a, b) => b.priceChangePercent24h - a.priceChangePercent24h);
    case 'recency':
    default:
      return sorted.sort((a, b) => {
        const aSince = a.freshestCandlesSinceCross ?? Number.MAX_SAFE_INTEGER;
        const bSince = b.freshestCandlesSinceCross ?? Number.MAX_SAFE_INTEGER;
        if (aSince !== bSince) return aSince - bSince;
        // Equal freshness: the more liquid pair is the more actionable one.
        return b.quoteVolume24h - a.quoteVolume24h;
      });
  }
}

/** TradingView deep link for the symbol at a given timeframe. */
export function tradingViewUrl(symbol: string, timeframe: Timeframe): string {
  const { tradingViewInterval } = TIMEFRAME_META[timeframe];
  return `https://www.tradingview.com/chart/?symbol=BINANCE:${symbol}&interval=${tradingViewInterval}`;
}

export function binanceUrl(baseAsset: string, quoteAsset: string): string {
  return `https://www.binance.com/en/trade/${baseAsset}_${quoteAsset}`;
}
