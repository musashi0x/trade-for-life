/**
 * Smoke tests for the contract types.
 *
 * These are not exhaustive — TypeScript's structural typing is the real test for the shape
 * of the types. What we want from this file is a one-line guarantee that the symbols we
 * export resolve to the values the Go side and the rest of the web app expect. If a name
 * goes missing or gets renamed, the import below fails to compile and the test file
 * surfaces the regression immediately.
 */
import { describe, it, expect } from 'vitest';
import type {
  CrossoverConfirmedEvent,
  OptOutEntry,
  PaperAccount,
  PaperActivityEntry,
  PaperActivityResponse,
  PaperBalance,
  PaperDeposit,
  PaperDepositRequest,
  PaperEquityPoint,
  PaperErrorCode,
  PaperFill,
  PaperOrder,
  PaperOrderList,
  PaperPosition,
  PaperSymbolRules,
  PlacePaperOcoRequest,
  PlacePaperOrderRequest,
  PlacePaperOrderResponse,
  TelegramAlertMessage,
  TelegramLinkResponse,
  TelegramLinkStatus,
  UpdateOptOutRequest,
  UpdateWatchlistDirectionRequest,
  WatchlistDirection,
  WatchlistResponse,
  WatchlistRow,
} from '../src/index.js';

describe('telegram contract types', () => {
  it('WatchlistDirection narrows to the three documented values', () => {
    const up: WatchlistDirection = 'UP_ONLY';
    const down: WatchlistDirection = 'DOWN_ONLY';
    const both: WatchlistDirection = 'BOTH';
    expect([up, down, both]).toEqual(['UP_ONLY', 'DOWN_ONLY', 'BOTH']);
  });

  it('CrossoverConfirmedEvent carries the cross+confirm payload', () => {
    const event: CrossoverConfirmedEvent = {
      eventId: 'sha256:symbol:4h:2026-08-20T09:00:00Z',
      symbol: 'BTCUSDT',
      timeframe: '4h',
      direction: 'UP',
      confirmClose: 67432.1,
      confirmCandleOpenTime: '2026-08-20T09:00:00Z',
      crossCandleOpenTime: '2026-08-20T05:00:00Z',
      ema7AtConfirm: 67280.0,
      ema25AtConfirm: 67200.0,
      detectedAt: '2026-08-20T09:00:01.234Z',
      catchUp: true,
    };
    expect(event.timeframe).toBe('4h');
    expect(event.confirmClose).toBe(67432.1);
    expect(event.catchUp).toBe(true);
  });

  it('TelegramLinkStatus shape matches the /v1/telegram/status response', () => {
    const status: TelegramLinkStatus = {
      linked: true,
      chatIdMasked: '...4521',
      linkedAt: '2026-08-20T10:00:00Z',
      revokedAt: null,
      optOutCount: 3,
      watchlistDirectedCount: 1,
    };
    expect(status.linked).toBe(true);
  });

  it('TelegramLinkResponse carries a deep link to t.me', () => {
    const link: TelegramLinkResponse = {
      linkToken: 'tok_abc',
      botUsername: 'TradeForLifeBot',
      deepLink: 'https://t.me/TradeForLifeBot?start=tok_abc',
      expiresInSec: 600,
    };
    expect(link.deepLink.startsWith('https://t.me/')).toBe(true);
  });

  it('OptOutEntry and UpdateOptOutRequest round-trip', () => {
    const entry: OptOutEntry = { symbol: 'BTCUSDT', createdAt: '2026-08-20T10:00:00Z' };
    const req: UpdateOptOutRequest = { symbols: [entry.symbol] };
    expect(req.symbols).toContain('BTCUSDT');
  });

  it('UpdateWatchlistDirectionRequest is a single-symbol payload', () => {
    const req: UpdateWatchlistDirectionRequest = {
      symbol: 'SOLUSDT',
      direction: 'UP_ONLY',
    };
    expect(req.direction).toBe('UP_ONLY');
  });

  it('WatchlistRow exposes the telegramDirection field', () => {
    const row: WatchlistRow = {
      symbol: 'ETHUSDT',
      enabledTimeframes: ['1h', '4h'],
      telegramDirection: 'BOTH',
      createdAt: '2026-08-20T10:00:00Z',
      updatedAt: '2026-08-20T10:00:00Z',
    };
    expect(row.telegramDirection).toBe('BOTH');
  });

  it('WatchlistResponse is a rows envelope', () => {
    const resp: WatchlistResponse = { rows: [], count: 0 };
    expect(resp.rows).toHaveLength(0);
    expect(resp.count).toBe(0);
  });

  it('TelegramAlertMessage carries the rendered text', () => {
    const msg: TelegramAlertMessage = {
      kind: 'GENERAL_CROSSOVER',
      symbol: 'BTCUSDT',
      price: 67432.1,
      priceChangePercent24h: 2.34,
      direction: 'UP',
      timeframe: '4h',
      confirmClose: 67432.1,
      text: 'Cặp: BTCUSDT\nGiá (nến xác nhận): 67,432.10\n24h: +2.34%\nXu hướng: TĂNG\nĐã có nến xác nhận ở khung 4H',
    };
    expect(msg.text).toContain('Đã có nến xác nhận ở khung 4H');
  });
});

describe('paper trading contract types', () => {
  const order: PaperOrder = {
    simulated: true,
    id: 'ord_1',
    clientOrderId: 'c0ffee00-0000-4000-8000-000000000001',
    symbol: 'BTCUSDT',
    side: 'BUY',
    type: 'LIMIT',
    price: '65000.00',
    quantity: '0.01000000',
    quoteQuantity: null,
    status: 'NEW',
    cancelReason: null,
    acceptedAt: '2026-10-06T08:00:00Z',
    updatedAt: '2026-10-06T08:00:00Z',
    stopPrice: null,
    trailingDelta: null,
    trailingTime: null,
    trailingExtreme: null,
    isWorking: true,
    workingTime: 1791273600000,
    orderListId: null,
    expiryReason: null,
  };

  const fill: PaperFill = {
    simulated: true,
    id: 'fill_1',
    orderId: 'ord_1',
    symbol: 'BTCUSDT',
    side: 'BUY',
    price: '65000.00',
    quantity: '0.01000000',
    quoteAmount: '650.00',
    fee: '0.65000000',
    feeRate: '0.001',
    liquidity: 'MAKER',
    referencePrice: '64990.00',
    filledAt: '2026-10-06T08:00:05Z',
  };

  it('keeps money fields as decimal strings and marks everything simulated', () => {
    expect(typeof order.quantity).toBe('string');
    expect(typeof fill.fee).toBe('string');
    expect(order.simulated).toBe(true);
    expect(fill.simulated).toBe(true);
  });

  it('PaperAccount carries balances, positions and a stale-equity flag', () => {
    const balance: PaperBalance = { asset: 'USDT', free: '9350.00', locked: '650.00' };
    const position: PaperPosition = {
      asset: 'BTC',
      symbol: 'BTCUSDT',
      quantity: '0.01000000',
      avgCost: '65000.00',
      realizedPnl: '0',
      markPrice: null,
      unrealizedPnl: null,
      priceStale: true,
    };
    const account: PaperAccount = {
      simulated: true,
      epoch: 0,
      startingBalance: '10000.00',
      balances: [balance],
      positions: [position],
      equity: '10000.00',
      equityStale: true,
      netDeposits: '0',
      totalPnl: '0',
      topupMax: '100000',
      depositRemaining: '990000',
      openOrderCount: 1,
      createdAt: '2026-10-06T08:00:00Z',
    };
    expect(account.positions[0]?.markPrice).toBeNull();
    expect(account.equityStale).toBe(true);
  });

  it('PaperAccount reports net deposits and a server-computed total PnL as decimal strings', () => {
    const toppedUp: PaperAccount = {
      simulated: true,
      epoch: 1,
      startingBalance: '10000',
      balances: [{ asset: 'USDT', free: '15000', locked: '0' }],
      positions: [],
      equity: '15000',
      equityStale: false,
      netDeposits: '5000',
      totalPnl: '0',
      topupMax: '100000',
      depositRemaining: '985000',
      openOrderCount: 0,
      createdAt: '2026-10-06T08:00:00Z',
    };
    expect(typeof toppedUp.netDeposits).toBe('string');
    expect(toppedUp.totalPnl).toBe('0');
  });

  it('PaperAccount reports the top-up allowance as decimal strings', () => {
    const atCap: Pick<PaperAccount, 'topupMax' | 'depositRemaining'> = {
      topupMax: '100000',
      depositRemaining: '0',
    };
    expect(typeof atCap.topupMax).toBe('string');
    expect(atCap.depositRemaining).toBe('0');
  });

  it('PaperDepositRequest needs only an amount; the clientRef is optional', () => {
    const bare: PaperDepositRequest = { amount: '5000' };
    const keyed: PaperDepositRequest = { amount: '5000.25', clientRef: 'topup-1' };
    expect(bare.clientRef).toBeUndefined();
    expect(keyed.clientRef).toBe('topup-1');
  });

  it('PlacePaperOrderRequest allows a quote-amount market buy and an idempotency key', () => {
    const req: PlacePaperOrderRequest = {
      symbol: 'ETHUSDT',
      side: 'BUY',
      type: 'MARKET',
      quoteQuantity: '100.00',
      clientOrderId: 'abc',
    };
    const resting: PlacePaperOrderResponse = { order, fill: null };
    const filled: PlacePaperOrderResponse = { order: { ...order, status: 'FILLED' }, fill };
    expect(req.quantity).toBeUndefined();
    expect(resting.fill).toBeNull();
    expect(filled.fill?.liquidity).toBe('MAKER');
  });

  it('PaperActivityResponse uses a numeric cursor', () => {
    const entry: PaperActivityEntry = {
      seq: 7,
      type: 'ORDER_FILLED',
      order,
      fill,
      deposit: null,
      createdAt: '2026-10-06T08:00:05Z',
      orderListId: null,
    };
    const reset: PaperActivityEntry = {
      seq: 8,
      type: 'ACCOUNT_RESET',
      order: null,
      fill: null,
      deposit: null,
      createdAt: '2026-10-06T09:00:00Z',
      orderListId: null,
    };
    const resp: PaperActivityResponse = { entries: [entry, reset], nextCursor: 8 };
    expect(resp.nextCursor).toBe(resp.entries.at(-1)?.seq);
  });

  it('an ACCOUNT_DEPOSIT activity entry carries the deposit and no order or fill', () => {
    const deposit: PaperDeposit = {
      simulated: true,
      id: 'dep-1',
      clientRef: 'topup-1',
      amount: '5000',
      createdAt: '2026-10-06T10:00:00Z',
    };
    const entry: PaperActivityEntry = {
      seq: 9,
      type: 'ACCOUNT_DEPOSIT',
      order: null,
      fill: null,
      deposit,
      createdAt: deposit.createdAt,
      orderListId: null,
    };
    expect(entry.deposit?.amount).toBe('5000');
    expect(entry.order).toBeNull();
    expect(entry.fill).toBeNull();
  });

  it('a stop order is NEW and not working until it triggers', () => {
    const stop: PaperOrder = {
      ...order,
      side: 'SELL',
      type: 'STOP_LOSS_LIMIT',
      price: '94.00',
      stopPrice: '95.00',
      trailingDelta: 100,
      isWorking: false,
      workingTime: null,
    };
    const triggered: PaperOrder = {
      ...stop,
      isWorking: true,
      workingTime: 1791273605000,
      trailingTime: 1791273601000,
      trailingExtreme: '120.00',
    };
    const entry: PaperActivityEntry = {
      seq: 9,
      type: 'ORDER_TRIGGERED',
      order: triggered,
      fill: null,
      createdAt: '2026-10-06T08:00:05Z',
      orderListId: null,
      deposit: null,
    };
    const req: PlacePaperOrderRequest = {
      symbol: 'BTCUSDT',
      side: 'SELL',
      type: 'STOP_LOSS_LIMIT',
      quantity: '1',
      price: '94.00',
      stopPrice: '95.00',
      trailingDelta: 100,
    };
    expect(stop.status).toBe('NEW');
    expect(entry.order?.isWorking).toBe(true);
    expect(typeof req.trailingDelta).toBe('number');
  });

  it('an expired OCO leg carries its list and expiry reason', () => {
    const leg: PaperOrder = {
      ...order,
      type: 'LIMIT_MAKER',
      status: 'EXPIRED',
      orderListId: 'list_1',
      expiryReason: 'OCO_TRIGGER',
    };
    expect(leg.cancelReason).toBeNull();
    expect(leg.expiryReason).toBe('OCO_TRIGGER');
  });

  it('PaperOrderList groups both OCO legs under one list id', () => {
    const req: PlacePaperOcoRequest = {
      symbol: 'BTCUSDT',
      side: 'SELL',
      quantity: '1',
      price: '110.00',
      stopPrice: '95.00',
      stopLimitPrice: '94.50',
    };
    const stopLeg: PaperOrder = {
      ...order,
      side: 'SELL',
      type: 'STOP_LOSS_LIMIT',
      price: req.stopLimitPrice,
      stopPrice: req.stopPrice,
      isWorking: false,
      workingTime: null,
      orderListId: 'list_1',
    };
    const limitLeg: PaperOrder = {
      ...order,
      side: 'SELL',
      type: 'LIMIT_MAKER',
      orderListId: 'list_1',
    };
    const list: PaperOrderList = {
      simulated: true,
      orderListId: 'list_1',
      listClientOrderId: 'c0ffee00-0000-4000-8000-000000000002',
      contingencyType: 'OCO',
      listStatusType: 'EXEC_STARTED',
      listOrderStatus: 'EXECUTING',
      symbol: 'BTCUSDT',
      orders: [stopLeg, limitLeg],
      createdAt: '2026-10-06T08:00:00Z',
      updatedAt: '2026-10-06T08:00:00Z',
    };
    expect(list.orders.every((o) => o.orderListId === list.orderListId)).toBe(true);
    expect(req.listClientOrderId).toBeUndefined();
  });

  it('PaperEquityPoint pairs a timestamp with equity, net deposits and PnL', () => {
    const before: PaperEquityPoint = {
      takenAt: '2026-10-06T08:00:00Z',
      equity: '10012.5',
      netDeposits: '0',
      pnl: '12.5',
    };
    const after: PaperEquityPoint = {
      takenAt: '2026-10-06T09:00:00Z',
      equity: '15012.5',
      netDeposits: '5000',
      pnl: '12.5',
    };
    expect(after.pnl).toBe(before.pnl);
    expect(typeof after.netDeposits).toBe('string');
  });

  it('PaperSymbolRules carries decimal-string filters, integer trailing bounds and flags', () => {
    const rules: PaperSymbolRules = {
      symbol: 'BTCUSDT',
      baseAsset: 'BTC',
      quoteAsset: 'USDT',
      tickSize: '0.01',
      stepSize: '0.00001',
      minQty: '0.00001',
      maxQty: null,
      minNotional: '5',
      minTrailingAboveDelta: 10,
      maxTrailingAboveDelta: 2000,
      minTrailingBelowDelta: 10,
      maxTrailingBelowDelta: 2000,
      allowTrailingStop: true,
      ocoAllowed: true,
      makerFee: '0.001',
      takerFee: '0.001',
    };
    expect(rules.maxQty).toBeNull();
    expect(typeof rules.minNotional).toBe('string');
    expect(rules.maxTrailingAboveDelta).toBe(2000);
  });

  it('PaperErrorCode lists the fifteen documented codes', () => {
    const codes: PaperErrorCode[] = [
      'PAPER_SYMBOL_UNAVAILABLE',
      'PAPER_INVALID_PRICE',
      'PAPER_INVALID_QUANTITY',
      'PAPER_MIN_NOTIONAL',
      'PAPER_INSUFFICIENT_BALANCE',
      'PAPER_PRICE_UNAVAILABLE',
      'PAPER_TOO_MANY_OPEN_ORDERS',
      'PAPER_ORDER_NOT_OPEN',
      'PAPER_INVALID_ORDER',
      'PAPER_WOULD_TRIGGER_IMMEDIATELY',
      'PAPER_WOULD_MATCH_IMMEDIATELY',
      'PAPER_INVALID_STOP_PRICE',
      'PAPER_INVALID_TRAILING_DELTA',
      'PAPER_INVALID_OCO_PRICES',
      'PAPER_DEPOSIT_LIMIT',
    ];
    expect(new Set(codes).size).toBe(15);
  });
});
