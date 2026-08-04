import { NextResponse, type NextRequest } from 'next/server';
import { BINANCE_REST_BASE, KLINE_LIMIT } from '@/lib/constants';
import { isTimeframe, timeframeMeta } from '@/lib/timeframes';
import { proxyBinance } from '../proxy';

/**
 * Binance lists symbols containing non-ASCII characters (for example `币安人生USDT`), so
 * an `[A-Z0-9]` allowlist would silently drop real pairs. Validation instead rejects the
 * characters that could alter the upstream URL, and the symbol is percent-encoded when
 * that URL is built.
 */
const UNSAFE_SYMBOL_CHARS = /[\s&?#/\\%=]/;

function isValidSymbol(symbol: string): boolean {
  return symbol.length >= 2 && symbol.length <= 32 && !UNSAFE_SYMBOL_CHARS.test(symbol);
}

export async function GET(request: NextRequest) {
  const symbol = request.nextUrl.searchParams.get('symbol') ?? '';
  const interval = request.nextUrl.searchParams.get('interval') ?? '';
  const limit = Number(request.nextUrl.searchParams.get('limit') ?? KLINE_LIMIT);

  // Validate before forwarding: the upstream URL is built from these values.
  if (!isValidSymbol(symbol)) {
    return NextResponse.json({ error: 'invalid_symbol' }, { status: 400 });
  }
  if (!isTimeframe(interval)) {
    return NextResponse.json({ error: 'invalid_interval' }, { status: 400 });
  }
  if (!Number.isInteger(limit) || limit < 1 || limit > 500) {
    return NextResponse.json({ error: 'invalid_limit' }, { status: 400 });
  }

  const { durationMs } = timeframeMeta(interval);
  // Cache for a fraction of the candle so a rebuild inside the same candle is free,
  // while a just-closed candle still surfaces quickly.
  const revalidateSeconds = Math.max(10, Math.floor(durationMs / 1000 / 10));

  const url = `${BINANCE_REST_BASE}/api/v3/klines?symbol=${encodeURIComponent(symbol)}&interval=${interval}&limit=${limit}`;
  return proxyBinance(url, revalidateSeconds);
}
