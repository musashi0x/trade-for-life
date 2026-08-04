import type { MtfConfirmation, ScanResult, SymbolInfo, Timeframe, TimeframeAnalysis } from '@/types';
import { TIMEFRAME_META, byDurationDesc } from '@/lib/timeframes';
import { isForming } from '@/lib/indicators/trend';

/**
 * Assembles a screener row. `formingTimeframes` is ordered freshest-alignment-first so
 * the UI can badge the most recent formation without re-sorting, and
 * `freshestCandlesSinceAlignment` is the default sort key for the whole table.
 */
export function buildScanResult(
  info: SymbolInfo,
  analyses: Partial<Record<Timeframe, TimeframeAnalysis>>,
  updatedAt: number,
  mtf: MtfConfirmation | null = null,
): ScanResult {
  const forming = (Object.values(analyses) as TimeframeAnalysis[])
    .filter((a) => isForming(a.state))
    .sort((a, b) => {
      const aSince = a.alignment.candlesSinceAlignment;
      const bSince = b.alignment.candlesSinceAlignment;
      if (aSince !== bSince) return aSince - bSince;
      // Tie-break on the longer timeframe, which carries more weight for a trader.
      return byDurationDesc(a.timeframe, b.timeframe);
    });

  const freshest = forming[0]?.alignment.candlesSinceAlignment ?? null;

  return {
    symbol: info.symbol,
    baseAsset: info.baseAsset,
    quoteAsset: info.quoteAsset,
    lastPrice: info.lastPrice,
    priceChangePercent24h: info.priceChangePercent24h,
    quoteVolume24h: info.quoteVolume24h,
    analyses,
    formingTimeframes: forming.map((a) => a.timeframe),
    freshestCandlesSinceAlignment: freshest,
    mtf,
    updatedAt,
  };
}

export function hasFormingTimeframe(result: ScanResult): boolean {
  return result.formingTimeframes.length > 0;
}

/** True when every enabled timeframe of a symbol lacked the history to be classified. */
export function isAllInsufficientHistory(
  analyses: Partial<Record<Timeframe, TimeframeAnalysis>>,
): boolean {
  const values = Object.values(analyses) as TimeframeAnalysis[];
  return values.length > 0 && values.every((a) => a.insufficientHistory);
}

export type SortKey = 'recency' | 'volume' | 'change';

export interface ResultFilter {
  timeframe?: Timeframe;
  direction?: 'UP' | 'DOWN';
  /** When true, only symbols holding a multi-timeframe confirmation are listed. */
  mtfOnly?: boolean;
  search?: string;
}

export function filterResults(results: readonly ScanResult[], filter: ResultFilter): ScanResult[] {
  const search = filter.search?.trim().toUpperCase();

  return results.filter((result) => {
    if (search && !result.symbol.includes(search)) return false;
    if (filter.mtfOnly && !result.mtf) return false;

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
        const aSince = a.freshestCandlesSinceAlignment ?? Number.MAX_SAFE_INTEGER;
        const bSince = b.freshestCandlesSinceAlignment ?? Number.MAX_SAFE_INTEGER;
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
