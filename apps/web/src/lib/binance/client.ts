import type { Candle, SymbolInfo, Timeframe } from '@/types';
import {
  EXCHANGE_INFO_WEIGHT,
  KLINE_LIMIT,
  KLINE_REQUEST_WEIGHT,
  LEVERAGED_TOKEN_SUFFIXES,
  REQUEST_MAX_RETRIES,
  TICKER_24H_ALL_WEIGHT,
} from '@/lib/constants';
import { timeframeMeta } from '@/lib/timeframes';
import {
  HttpError,
  RateLimitError,
  WeightedRequestQueue,
  retryDelayMs,
  shouldRetry,
} from './rateLimiter';

/** Raw shapes we consume from Binance. Only the fields we actually read are declared. */
interface RawExchangeSymbol {
  symbol: string;
  status: string;
  baseAsset: string;
  quoteAsset: string;
  isSpotTradingAllowed: boolean;
}

interface RawTicker {
  symbol: string;
  lastPrice: string;
  priceChangePercent: string;
  quoteVolume: string;
}

export type RawKline = [
  number, // open time
  string, // open
  string, // high
  string, // low
  string, // close
  string, // volume
  number, // close time
  ...unknown[],
];

export interface UniverseFilterOptions {
  minQuoteVolume24h: number;
}

/**
 * Leveraged tokens track a multiple of the underlying and distort every EMA signal.
 *
 * A bare suffix match is not enough: real assets such as `JUP` and `SUPER` end in one
 * of these strings without being leveraged. A token only counts as leveraged when
 * stripping the suffix leaves an asset that is itself listed — `BTCUP` is leveraged
 * because `BTC` exists, while `JUP` is not because `J` does not.
 */
export function isLeveragedToken(baseAsset: string, knownAssets?: ReadonlySet<string>): boolean {
  for (const suffix of LEVERAGED_TOKEN_SUFFIXES) {
    if (!baseAsset.endsWith(suffix) || baseAsset.length <= suffix.length) continue;
    const underlying = baseAsset.slice(0, -suffix.length);
    if (!knownAssets || knownAssets.has(underlying)) return true;
  }
  return false;
}

export function isEligibleSymbol(
  raw: RawExchangeSymbol,
  knownAssets?: ReadonlySet<string>,
): boolean {
  return (
    raw.status === 'TRADING' &&
    raw.quoteAsset === 'USDT' &&
    raw.isSpotTradingAllowed === true &&
    !isLeveragedToken(raw.baseAsset, knownAssets)
  );
}

/** Base assets of every actively trading USDT spot pair, used to detect leveraged tokens. */
export function knownBaseAssets(symbols: readonly RawExchangeSymbol[]): Set<string> {
  return new Set(
    symbols.filter((s) => s.status === 'TRADING' && s.quoteAsset === 'USDT').map((s) => s.baseAsset),
  );
}

/**
 * Joins the exchange-information listing with the 24h ticker snapshot and applies the
 * volume floor. Kept pure so the filter rules are testable without a network call.
 */
export function buildUniverse(
  symbols: readonly RawExchangeSymbol[],
  tickers: readonly RawTicker[],
  options: UniverseFilterOptions,
): SymbolInfo[] {
  const tickerBySymbol = new Map(tickers.map((t) => [t.symbol, t]));
  const assets = knownBaseAssets(symbols);

  const universe: SymbolInfo[] = [];
  for (const raw of symbols) {
    if (!isEligibleSymbol(raw, assets)) continue;

    const ticker = tickerBySymbol.get(raw.symbol);
    if (!ticker) continue;

    const quoteVolume24h = Number(ticker.quoteVolume);
    if (!Number.isFinite(quoteVolume24h) || quoteVolume24h < options.minQuoteVolume24h) continue;

    universe.push({
      symbol: raw.symbol,
      baseAsset: raw.baseAsset,
      quoteAsset: raw.quoteAsset,
      quoteVolume24h,
      lastPrice: Number(ticker.lastPrice),
      priceChangePercent24h: Number(ticker.priceChangePercent),
    });
  }

  // Highest volume first: the sweep processes the most liquid pairs before the tail.
  return universe.sort((a, b) => b.quoteVolume24h - a.quoteVolume24h);
}

/**
 * Converts a raw kline array into candles, dropping the final entry when it is still
 * open. Every downstream computation depends on closed candles only — an in-progress
 * candle repaints and would make trend states flicker.
 */
export function parseKlines(raw: readonly RawKline[], now: number): Candle[] {
  const candles: Candle[] = raw.map((k) => ({
    openTime: k[0],
    open: Number(k[1]),
    high: Number(k[2]),
    low: Number(k[3]),
    close: Number(k[4]),
    volume: Number(k[5]),
    closeTime: k[6],
  }));

  const last = candles[candles.length - 1];
  if (last && last.closeTime >= now) candles.pop();

  return candles;
}

export interface BinanceClientOptions {
  /** Base path for requests. Defaults to the local proxy route handlers. */
  basePath?: string;
  queue?: WeightedRequestQueue;
  fetchImpl?: typeof fetch;
  now?: () => number;
  sleep?: (ms: number) => Promise<void>;
}

export class BinanceClient {
  readonly queue: WeightedRequestQueue;
  private readonly basePath: string;
  private readonly fetchImpl: typeof fetch;
  private readonly now: () => number;
  private readonly sleep: (ms: number) => Promise<void>;

  constructor(options: BinanceClientOptions = {}) {
    this.basePath = options.basePath ?? '/api/binance';
    this.queue = options.queue ?? new WeightedRequestQueue();
    this.fetchImpl = options.fetchImpl ?? globalThis.fetch.bind(globalThis);
    this.now = options.now ?? (() => Date.now());
    this.sleep = options.sleep ?? ((ms) => new Promise((r) => setTimeout(r, ms)));
  }

  private async request<T>(path: string, weight: number): Promise<T> {
    let lastError: unknown;

    for (let attempt = 0; attempt < REQUEST_MAX_RETRIES; attempt++) {
      try {
        return await this.queue.schedule(weight, async () => {
          const response = await this.fetchImpl(`${this.basePath}${path}`);

          if (response.status === 429 || response.status === 418) {
            const header = response.headers.get('retry-after');
            const retryAfterMs = header ? Number(header) * 1000 : retryDelayMs(attempt);
            this.queue.backoff(retryAfterMs);
            throw new RateLimitError(
              `Binance rate limit hit (${response.status})`,
              retryAfterMs,
              response.status,
            );
          }

          if (!response.ok) {
            throw new HttpError(`Binance request failed: ${response.status}`, response.status);
          }

          return (await response.json()) as T;
        });
      } catch (error) {
        lastError = error;
        if (!shouldRetry(error, attempt)) break;
        const delay =
          error instanceof RateLimitError ? error.retryAfterMs : retryDelayMs(attempt);
        await this.sleep(delay);
      }
    }

    throw lastError;
  }

  async fetchExchangeInfo(): Promise<RawExchangeSymbol[]> {
    const data = await this.request<{ symbols: RawExchangeSymbol[] }>(
      '/exchangeInfo',
      EXCHANGE_INFO_WEIGHT,
    );
    return data.symbols;
  }

  async fetch24hTickers(): Promise<RawTicker[]> {
    return this.request<RawTicker[]>('/ticker24h', TICKER_24H_ALL_WEIGHT);
  }

  async fetchUniverse(options: UniverseFilterOptions): Promise<SymbolInfo[]> {
    const [symbols, tickers] = await Promise.all([
      this.fetchExchangeInfo(),
      this.fetch24hTickers(),
    ]);
    return buildUniverse(symbols, tickers, options);
  }

  async fetchKlines(symbol: string, timeframe: Timeframe): Promise<Candle[]> {
    // Validates the timeframe before any network call is issued.
    const { interval } = timeframeMeta(timeframe);
    const raw = await this.request<RawKline[]>(
      `/klines?symbol=${encodeURIComponent(symbol)}&interval=${interval}&limit=${KLINE_LIMIT}`,
      KLINE_REQUEST_WEIGHT,
    );
    return parseKlines(raw, this.now());
  }
}
