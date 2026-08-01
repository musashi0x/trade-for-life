import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  KlineStream,
  parseCandleCloseMessage,
  reconnectDelayMs,
  streamName,
  type CandleCloseEvent,
  type ConnectionStatus,
} from './klineStream';

function klineMessage(closed: boolean, overrides: Record<string, unknown> = {}) {
  return {
    stream: 'btcusdt@kline_1h',
    data: {
      s: 'BTCUSDT',
      k: {
        t: 1_000,
        T: 4_599_999,
        i: '1h',
        o: '100',
        h: '110',
        l: '95',
        c: '105',
        v: '42',
        x: closed,
        ...overrides,
      },
    },
  };
}

describe('streamName', () => {
  it('builds a lowercase combined-stream name', () => {
    expect(streamName('BTCUSDT', '15m')).toBe('btcusdt@kline_15m');
  });

  it('rejects an unsupported timeframe', () => {
    expect(() => streamName('BTCUSDT', '3m' as never)).toThrow(/Unsupported timeframe/);
  });
});

describe('parseCandleCloseMessage', () => {
  it('parses a closed candle', () => {
    const parsed = parseCandleCloseMessage(klineMessage(true));

    expect(parsed).toEqual<CandleCloseEvent>({
      symbol: 'BTCUSDT',
      timeframe: '1h',
      candle: {
        openTime: 1_000,
        open: 100,
        high: 110,
        low: 95,
        close: 105,
        volume: 42,
        closeTime: 4_599_999,
      },
    });
  });

  it('ignores an in-progress candle', () => {
    expect(parseCandleCloseMessage(klineMessage(false))).toBeNull();
  });

  it('ignores an unsupported interval', () => {
    expect(parseCandleCloseMessage(klineMessage(true, { i: '3m' }))).toBeNull();
  });

  it('ignores a payload with no kline data', () => {
    expect(parseCandleCloseMessage({ stream: 'x', data: {} })).toBeNull();
    expect(parseCandleCloseMessage(null)).toBeNull();
    expect(parseCandleCloseMessage({})).toBeNull();
  });
});

describe('reconnectDelayMs', () => {
  it('backs off exponentially', () => {
    expect(reconnectDelayMs(0)).toBe(1_000);
    expect(reconnectDelayMs(1)).toBe(2_000);
    expect(reconnectDelayMs(2)).toBe(4_000);
  });

  it('caps at 30 seconds', () => {
    expect(reconnectDelayMs(10)).toBe(30_000);
    expect(reconnectDelayMs(100)).toBe(30_000);
  });
});

/** Minimal WebSocket stand-in that lets a test drive open/message/close by hand. */
class FakeSocket {
  static instances: FakeSocket[] = [];

  onopen: (() => void) | null = null;
  onmessage: ((event: MessageEvent) => void) | null = null;
  onerror: (() => void) | null = null;
  onclose: (() => void) | null = null;
  readyState = 0;
  closed = false;

  constructor(readonly url: string) {
    FakeSocket.instances.push(this);
  }

  open() {
    this.readyState = 1;
    this.onopen?.();
  }

  emit(payload: unknown) {
    this.onmessage?.({ data: JSON.stringify(payload) } as MessageEvent);
  }

  drop() {
    this.readyState = 3;
    this.onclose?.();
  }

  close() {
    this.closed = true;
    this.readyState = 3;
  }
}

describe('KlineStream', () => {
  beforeEach(() => {
    vi.useFakeTimers();
    FakeSocket.instances = [];
    vi.stubGlobal('WebSocket', { OPEN: 1, CONNECTING: 0 });
  });

  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  function makeStream(overrides: Partial<Parameters<typeof buildStream>[0]> = {}) {
    return buildStream(overrides);
  }

  function buildStream(overrides: {
    onCandleClose?: (e: CandleCloseEvent) => void;
    onStatusChange?: (s: ConnectionStatus) => void;
    onReconnected?: (ms: number) => void;
  }) {
    const events: CandleCloseEvent[] = [];
    const statuses: ConnectionStatus[] = [];
    const downtimes: number[] = [];

    const stream = new KlineStream({
      baseUrl: 'wss://test',
      wsFactory: (url) => new FakeSocket(url) as unknown as WebSocket,
      onCandleClose: overrides.onCandleClose ?? ((e) => events.push(e)),
      onStatusChange: overrides.onStatusChange ?? ((s) => statuses.push(s)),
      onReconnected: overrides.onReconnected ?? ((ms) => downtimes.push(ms)),
    });

    return { stream, events, statuses, downtimes };
  }

  it('subscribes to every symbol/timeframe combination', () => {
    const { stream } = makeStream();
    stream.setSubscriptions(['BTCUSDT', 'ETHUSDT'], ['1h', '4h']);

    expect(stream.getStreams()).toEqual([
      'btcusdt@kline_1h',
      'btcusdt@kline_4h',
      'ethusdt@kline_1h',
      'ethusdt@kline_4h',
    ]);
    expect(FakeSocket.instances[0]!.url).toContain('btcusdt@kline_1h/btcusdt@kline_4h');
  });

  it('emits only closed candles', () => {
    const { stream, events } = makeStream();
    stream.setSubscriptions(['BTCUSDT'], ['1h']);
    const socket = FakeSocket.instances[0]!;
    socket.open();

    socket.emit(klineMessage(false));
    expect(events).toHaveLength(0);

    socket.emit(klineMessage(true));
    expect(events).toHaveLength(1);
    expect(events[0]!.candle.close).toBe(105);
  });

  it('survives a malformed frame', () => {
    const { stream, events } = makeStream();
    stream.setSubscriptions(['BTCUSDT'], ['1h']);
    const socket = FakeSocket.instances[0]!;
    socket.open();

    socket.onmessage?.({ data: 'not json' } as MessageEvent);
    expect(events).toHaveLength(0);

    socket.emit(klineMessage(true));
    expect(events).toHaveLength(1);
  });

  it('reconnects with backoff and reports the downtime', async () => {
    const { stream, statuses, downtimes } = makeStream();
    stream.setSubscriptions(['BTCUSDT'], ['1h']);
    FakeSocket.instances[0]!.open();
    expect(stream.getStatus()).toBe('open');

    FakeSocket.instances[0]!.drop();
    expect(stream.getStatus()).toBe('reconnecting');
    expect(FakeSocket.instances).toHaveLength(1);

    await vi.advanceTimersByTimeAsync(1_000);
    expect(FakeSocket.instances).toHaveLength(2);

    FakeSocket.instances[1]!.open();
    expect(stream.getStatus()).toBe('open');
    expect(downtimes[0]).toBeGreaterThanOrEqual(1_000);
    expect(statuses).toContain('reconnecting');
  });

  it('re-subscribes to the same streams after reconnecting', async () => {
    const { stream } = makeStream();
    stream.setSubscriptions(['BTCUSDT'], ['1h', '4h']);
    FakeSocket.instances[0]!.open();
    FakeSocket.instances[0]!.drop();

    await vi.advanceTimersByTimeAsync(1_000);

    expect(FakeSocket.instances[1]!.url).toBe(FakeSocket.instances[0]!.url);
  });

  it('does not reconnect when the caller closed the stream', async () => {
    const { stream } = makeStream();
    stream.setSubscriptions(['BTCUSDT'], ['1h']);
    FakeSocket.instances[0]!.open();

    stream.close();
    await vi.advanceTimersByTimeAsync(60_000);

    expect(FakeSocket.instances).toHaveLength(1);
    expect(stream.getStatus()).toBe('closed');
  });

  it('goes idle when the watchlist empties', () => {
    const { stream } = makeStream();
    stream.setSubscriptions(['BTCUSDT'], ['1h']);
    FakeSocket.instances[0]!.open();

    stream.setSubscriptions([], ['1h']);

    expect(stream.getStatus()).toBe('idle');
    expect(stream.getStreams()).toEqual([]);
  });

  it('does not reconnect when the subscription set is unchanged', () => {
    const { stream } = makeStream();
    stream.setSubscriptions(['BTCUSDT'], ['1h']);
    stream.setSubscriptions(['BTCUSDT'], ['1h']);

    expect(FakeSocket.instances).toHaveLength(1);
  });
});
