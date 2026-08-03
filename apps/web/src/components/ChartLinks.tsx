import type { Timeframe } from '@/types';
import { binanceUrl, tradingViewUrl } from '@/lib/scanner/results';

const linkClass =
  'text-xs text-[var(--color-accent)] underline-offset-2 hover:underline focus:underline';

export function ChartLinks({
  symbol,
  baseAsset,
  quoteAsset,
  timeframe,
}: {
  symbol: string;
  baseAsset: string;
  quoteAsset: string;
  timeframe: Timeframe;
}) {
  return (
    <span className="inline-flex gap-2">
      <a
        className={linkClass}
        href={tradingViewUrl(symbol, timeframe)}
        target="_blank"
        rel="noopener noreferrer"
      >
        TradingView
      </a>
      <a
        className={linkClass}
        href={binanceUrl(baseAsset, quoteAsset)}
        target="_blank"
        rel="noopener noreferrer"
      >
        Binance
      </a>
    </span>
  );
}
