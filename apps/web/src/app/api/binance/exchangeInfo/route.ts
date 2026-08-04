import { BINANCE_REST_BASE } from '@/lib/constants';
import { proxyBinance } from '../proxy';

// The symbol universe changes only on listings and delistings.
export const revalidate = 3600;

interface RawSymbol {
  symbol: string;
  status: string;
  baseAsset: string;
  quoteAsset: string;
  isSpotTradingAllowed: boolean;
}

/** Keeps only the five fields the universe filter reads, out of ~40 per symbol. */
function projectSymbols(body: unknown): { symbols: RawSymbol[] } {
  const symbols = (body as { symbols?: RawSymbol[] })?.symbols ?? [];
  return {
    symbols: symbols
      .filter((s) => s.quoteAsset === 'USDT')
      .map(({ symbol, status, baseAsset, quoteAsset, isSpotTradingAllowed }) => ({
        symbol,
        status,
        baseAsset,
        quoteAsset,
        isSpotTradingAllowed,
      })),
  };
}

export async function GET() {
  return proxyBinance(
    `${BINANCE_REST_BASE}/api/v3/exchangeInfo?permissions=SPOT`,
    3600,
    projectSymbols,
  );
}
