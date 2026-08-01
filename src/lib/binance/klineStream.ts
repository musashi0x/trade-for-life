import type { Candle, Timeframe } from '@/types';
import { BINANCE_WS_BASE, WS_MAX_BACKOFF_MS } from '@/lib/constants';
import { timeframeMeta } from '@/lib/timeframes';

export type ConnectionStatus = 'idle' | 'connecting' | 'open' | 'reconnecting' | 'closed';

export interface CandleCloseEvent {
  symbol: string;
  timeframe: Timeframe;
  candle: Candle;
}

/** Raw combined-stream payload. Only the fields we read are declared. */
interface RawKlineMessage {
  stream?: string;
  data?: {
    s: string;
    k: {
      t: number;
      T: number;
      i: string;
      o: string;
      h: string;
      l: string;
      c: string;
      v: string;
      /** True once the candle has closed. */
      x: boolean;
    };
  };
}

export function streamName(symbol: string, timeframe: Timeframe): string {
  return `${symbol.toLowerCase()}@kline_${timeframeMeta(timeframe).interval}`;
}

/**
 * Converts a closed-candle payload. Returns null for in-progress updates, which must
 * never reach the indicator layer: an open candle repaints and would make trend states
 * flicker between closes.
 */
export function parseCandleCloseMessage(raw: unknown): CandleCloseEvent | null {
  const message = raw as RawKlineMessage;
  const data = message?.data;
  if (!data?.k || data.k.x !== true) return null;

  const interval = data.k.i;
  // Guard: an interval we do not support would break the timeframe registry contract.
  let timeframe: Timeframe;
  try {
    timeframe = interval as Timeframe;
    timeframeMeta(interval);
  } catch {
    return null;
  }

  return {
    symbol: data.s,
    timeframe,
    candle: {
      openTime: data.k.t,
      open: Number(data.k.o),
      high: Number(data.k.h),
      low: Number(data.k.l),
      close: Number(data.k.c),
      volume: Number(data.k.v),
      closeTime: data.k.T,
    },
  };
}

/** Exponential reconnect backoff, capped so a long outage still retries every 30s. */
export function reconnectDelayMs(attempt: number): number {
  return Math.min(WS_MAX_BACKOFF_MS, 1_000 * 2 ** attempt);
}

export interface KlineStreamOptions {
  onCandleClose: (event: CandleCloseEvent) => void;
  onStatusChange?: (status: ConnectionStatus) => void;
  /** Called after a reconnect so the caller can REST-backfill the gap. */
  onReconnected?: (downtimeMs: number) => void;
  wsFactory?: (url: string) => WebSocket;
  baseUrl?: string;
}

/**
 * Maintains a combined kline stream for the watchlist symbols.
 *
 * Binance caps streams per connection, which is why only watchlist symbols get a live
 * stream — the full universe is covered by the REST sweep instead.
 */
export class KlineStream {
  private socket: WebSocket | null = null;
  private streams = new Set<string>();
  private status: ConnectionStatus = 'idle';
  private attempt = 0;
  private reconnectTimer: ReturnType<typeof setTimeout> | null = null;
  private disconnectedAt: number | null = null;
  private closedByCaller = false;

  private readonly baseUrl: string;
  private readonly wsFactory: (url: string) => WebSocket;

  constructor(private readonly options: KlineStreamOptions) {
    this.baseUrl = options.baseUrl ?? BINANCE_WS_BASE;
    this.wsFactory = options.wsFactory ?? ((url) => new WebSocket(url));
  }

  getStatus(): ConnectionStatus {
    return this.status;
  }

  getStreams(): string[] {
    return [...this.streams];
  }

  private setStatus(status: ConnectionStatus): void {
    if (this.status === status) return;
    this.status = status;
    this.options.onStatusChange?.(status);
  }

  /** Replaces the subscription set, reconnecting only when it actually changed. */
  setSubscriptions(symbols: readonly string[], timeframes: readonly Timeframe[]): void {
    const next = new Set<string>();
    for (const symbol of symbols) {
      for (const timeframe of timeframes) next.add(streamName(symbol, timeframe));
    }

    const unchanged =
      next.size === this.streams.size && [...next].every((s) => this.streams.has(s));
    if (unchanged) return;

    this.streams = next;
    this.reconnect();
  }

  private buildUrl(): string | null {
    if (this.streams.size === 0) return null;
    return `${this.baseUrl}/stream?streams=${[...this.streams].join('/')}`;
  }

  private clearReconnectTimer(): void {
    if (this.reconnectTimer !== null) {
      clearTimeout(this.reconnectTimer);
      this.reconnectTimer = null;
    }
  }

  private teardownSocket(): void {
    if (!this.socket) return;
    // Detach handlers first so our own close does not trigger a reconnect.
    this.socket.onopen = null;
    this.socket.onmessage = null;
    this.socket.onerror = null;
    this.socket.onclose = null;
    if (this.socket.readyState === WebSocket.OPEN || this.socket.readyState === WebSocket.CONNECTING) {
      this.socket.close();
    }
    this.socket = null;
  }

  private reconnect(): void {
    this.clearReconnectTimer();
    this.teardownSocket();

    const url = this.buildUrl();
    if (url === null) {
      this.setStatus('idle');
      return;
    }

    this.setStatus(this.attempt === 0 ? 'connecting' : 'reconnecting');
    const socket = this.wsFactory(url);
    this.socket = socket;

    socket.onopen = () => {
      const downtime = this.disconnectedAt === null ? 0 : Date.now() - this.disconnectedAt;
      this.attempt = 0;
      this.disconnectedAt = null;
      this.setStatus('open');
      if (downtime > 0) this.options.onReconnected?.(downtime);
    };

    socket.onmessage = (event: MessageEvent) => {
      let payload: unknown;
      try {
        payload = JSON.parse(String(event.data));
      } catch {
        return; // A malformed frame is not worth tearing the connection down for.
      }
      const parsed = parseCandleCloseMessage(payload);
      if (parsed) this.options.onCandleClose(parsed);
    };

    socket.onerror = () => {
      // `onclose` always follows, and that is where reconnection is handled.
    };

    socket.onclose = () => {
      this.socket = null;
      if (this.closedByCaller) {
        this.setStatus('closed');
        return;
      }
      if (this.disconnectedAt === null) this.disconnectedAt = Date.now();
      this.setStatus('reconnecting');
      const delay = reconnectDelayMs(this.attempt);
      this.attempt += 1;
      this.reconnectTimer = setTimeout(() => this.reconnect(), delay);
    };
  }

  connect(): void {
    this.closedByCaller = false;
    this.attempt = 0;
    this.reconnect();
  }

  close(): void {
    this.closedByCaller = true;
    this.clearReconnectTimer();
    this.teardownSocket();
    this.streams.clear();
    this.setStatus('closed');
  }
}
