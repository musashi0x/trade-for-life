import { BINANCE_REST_BASE } from '@/lib/constants';
import { proxyBinance } from '../proxy';

export const revalidate = 60;

interface RawTicker {
  symbol: string;
  lastPrice: string;
  priceChangePercent: string;
  quoteVolume: string;
}

/** Keeps only the four fields the universe builder reads, out of ~20 per ticker. */
function projectTickers(body: unknown): RawTicker[] {
  const tickers = Array.isArray(body) ? (body as RawTicker[]) : [];
  return tickers
    .filter((t) => t.symbol?.endsWith('USDT'))
    .map(({ symbol, lastPrice, priceChangePercent, quoteVolume }) => ({
      symbol,
      lastPrice,
      priceChangePercent,
      quoteVolume,
    }));
}

export async function GET() {
  return proxyBinance(`${BINANCE_REST_BASE}/api/v3/ticker/24hr`, 60, projectTickers);
}
