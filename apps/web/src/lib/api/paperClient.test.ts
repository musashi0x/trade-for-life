import { describe, it, expect, vi } from 'vitest';
import type {
  PaperAccount,
  PaperDeposit,
  PaperFill,
  PaperOrder,
  PaperOrderList,
  PaperSymbolRules,
} from '@trade-for-life/contracts';
import { PaperClient } from './paperClient';
import { ApiError } from './marketData';

function jsonResponse(status: number, body: unknown, headers: Record<string, string> = {}) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'content-type': 'application/json', ...headers },
  });
}

const BASE = 'https://api.test';

const order: PaperOrder = {
  simulated: true,
  id: 'ord_1',
  clientOrderId: 'cid-1',
  symbol: 'BTCUSDT',
  side: 'BUY',
  type: 'LIMIT',
  price: '65000.00',
  quantity: '0.01',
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
  id: 'f1',
  orderId: 'ord_1',
  symbol: 'BTCUSDT',
  side: 'BUY',
  price: '65000.00',
  quantity: '0.01',
  quoteAmount: '650.00',
  fee: '0.65',
  feeRate: '0.001',
  liquidity: 'TAKER',
  referencePrice: '64990.00',
  filledAt: '2026-10-06T08:00:01Z',
};

const account: PaperAccount = {
  simulated: true,
  epoch: 0,
  startingBalance: '10000.00',
  balances: [{ asset: 'USDT', free: '10000.00', locked: '0' }],
  positions: [],
  equity: '10000.00',
  equityStale: false,
  netDeposits: '0',
  netTransfers: '0',
  totalPnl: '0',
  topupMax: '100000',
  depositRemaining: '990000',
  openOrderCount: 0,
  createdAt: '2026-10-06T08:00:00Z',
};

const deposit: PaperDeposit = {
  simulated: true,
  id: 'dep_1',
  clientRef: 'topup-1',
  amount: '5000',
  createdAt: '2026-10-06T10:00:00Z',
};

function make(
  fetchImpl: typeof fetch,
  extra: Partial<ConstructorParameters<typeof PaperClient>[0]> = {},
) {
  return new PaperClient({ getToken: async () => 'tok', baseUrl: BASE, fetchImpl, ...extra });
}

function call(fetchImpl: ReturnType<typeof vi.fn>, n = 0) {
  const [url, init] = fetchImpl.mock.calls[n] as [string, RequestInit];
  return { url, init, headers: new Headers(init.headers) };
}

describe('PaperClient', () => {
  it('GET /v1/paper/account sends the bearer token and returns the account', async () => {
    const fetchImpl = vi.fn().mockResolvedValue(jsonResponse(200, account));
    const out = await make(fetchImpl).getAccount();
    expect(out.simulated).toBe(true);
    expect(out.equity).toBe('10000.00');
    const c = call(fetchImpl);
    expect(c.url).toBe(`${BASE}/v1/paper/account`);
    expect(c.headers.get('authorization')).toBe('Bearer tok');
  });

  it('POST /v1/paper/account/reset returns the fresh account', async () => {
    const fetchImpl = vi.fn().mockResolvedValue(jsonResponse(200, { ...account, epoch: 1 }));
    const out = await make(fetchImpl).resetAccount();
    expect(out.epoch).toBe(1);
    const c = call(fetchImpl);
    expect(c.url).toBe(`${BASE}/v1/paper/account/reset`);
    expect(c.init.method).toBe('POST');
  });

  it('POST /v1/paper/account/deposit sends the amount and returns the deposit', async () => {
    const fetchImpl = vi.fn().mockResolvedValue(jsonResponse(201, deposit));
    const out = await make(fetchImpl).deposit({ amount: '5000', clientRef: 'topup-1' });
    expect(out).toEqual(deposit);
    const c = call(fetchImpl);
    expect(c.url).toBe(`${BASE}/v1/paper/account/deposit`);
    expect(c.init.method).toBe('POST');
    expect(c.headers.get('authorization')).toBe('Bearer tok');
    expect(c.headers.get('content-type')).toBe('application/json');
    expect(JSON.parse(c.init.body as string)).toEqual({ amount: '5000', clientRef: 'topup-1' });
  });

  it('treats a replayed deposit (200) like a created one', async () => {
    const fetchImpl = vi.fn().mockResolvedValue(jsonResponse(200, deposit));
    const out = await make(fetchImpl).deposit({ amount: '5000', clientRef: 'topup-1' });
    expect(out.id).toBe('dep_1');
  });

  it('generates a deposit clientRef when the caller omits one', async () => {
    const fetchImpl = vi.fn().mockResolvedValue(jsonResponse(201, deposit));
    await make(fetchImpl, { idGenerator: () => 'generated-ref' }).deposit({ amount: '25.5' });
    expect(JSON.parse(call(fetchImpl).init.body as string)).toEqual({
      amount: '25.5',
      clientRef: 'generated-ref',
    });
  });

  it('reuses the same deposit clientRef when a 429 forces a retry', async () => {
    const fetchImpl = vi
      .fn()
      .mockResolvedValueOnce(
        jsonResponse(
          429,
          { error: { code: 'rate_limited', message: 'slow down' } },
          { 'retry-after': '1' },
        ),
      )
      .mockResolvedValueOnce(jsonResponse(201, deposit));
    const sleep = vi.fn().mockResolvedValue(undefined);
    const idGenerator = vi.fn().mockReturnValueOnce('ref-1').mockReturnValueOnce('ref-2');
    await make(fetchImpl, { sleep, idGenerator }).deposit({ amount: '100' });
    expect(sleep).toHaveBeenCalledWith(1000);
    expect(idGenerator).toHaveBeenCalledOnce();
    const first = JSON.parse(call(fetchImpl, 0).init.body as string) as { clientRef: string };
    const second = JSON.parse(call(fetchImpl, 1).init.body as string) as { clientRef: string };
    expect(first.clientRef).toBe('ref-1');
    expect(second.clientRef).toBe('ref-1');
  });

  it('surfaces a deposit over the limit as PAPER_DEPOSIT_LIMIT with the server message', async () => {
    const message =
      'deposit 20000 USDT would take the starting balance plus top-ups to 1010000 USDT, above the limit of 1000000 USDT; at most 10000 USDT can be added';
    const fetchImpl = vi
      .fn()
      .mockResolvedValue(jsonResponse(400, { error: { code: 'PAPER_DEPOSIT_LIMIT', message } }));
    const err = await make(fetchImpl)
      .deposit({ amount: '20000' })
      .catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect((err as ApiError).status).toBe(400);
    expect((err as ApiError).code).toBe('PAPER_DEPOSIT_LIMIT');
    expect((err as ApiError).message).toBe(message);
  });

  it('POST /v1/paper/orders generates a clientOrderId when the caller omits one', async () => {
    const fetchImpl = vi.fn().mockResolvedValue(jsonResponse(201, { order, fill }));
    const out = await make(fetchImpl).placeOrder({
      symbol: 'BTCUSDT',
      side: 'BUY',
      type: 'MARKET',
      quantity: '0.01',
    });
    expect(out.fill?.quoteAmount).toBe('650.00');
    const c = call(fetchImpl);
    expect(c.url).toBe(`${BASE}/v1/paper/orders`);
    expect(c.init.method).toBe('POST');
    expect(c.headers.get('content-type')).toBe('application/json');
    const body = JSON.parse(c.init.body as string) as Record<string, string>;
    expect(body.clientOrderId).toMatch(
      /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/,
    );
    expect(body).toMatchObject({
      symbol: 'BTCUSDT',
      side: 'BUY',
      type: 'MARKET',
      quantity: '0.01',
    });
  });

  it('keeps a caller-supplied clientOrderId', async () => {
    const fetchImpl = vi.fn().mockResolvedValue(jsonResponse(201, { order, fill: null }));
    await make(fetchImpl).placeOrder({
      symbol: 'BTCUSDT',
      side: 'SELL',
      type: 'LIMIT',
      quantity: '1',
      price: '70000',
      clientOrderId: 'mine',
    });
    const body = JSON.parse(call(fetchImpl).init.body as string) as Record<string, string>;
    expect(body.clientOrderId).toBe('mine');
    expect(body.price).toBe('70000');
  });

  it('reuses the same clientOrderId when a 429 forces a retry', async () => {
    const fetchImpl = vi
      .fn()
      .mockResolvedValueOnce(
        jsonResponse(
          429,
          { error: { code: 'rate_limited', message: 'slow down' } },
          { 'retry-after': '2' },
        ),
      )
      .mockResolvedValueOnce(jsonResponse(201, { order, fill: null }));
    const sleep = vi.fn().mockResolvedValue(undefined);
    const idGenerator = vi.fn().mockReturnValueOnce('id-1').mockReturnValueOnce('id-2');
    await make(fetchImpl, { sleep, idGenerator }).placeOrder({
      symbol: 'BTCUSDT',
      side: 'BUY',
      type: 'MARKET',
      quantity: '1',
    });
    expect(sleep).toHaveBeenCalledWith(2000);
    expect(idGenerator).toHaveBeenCalledOnce();
    const first = JSON.parse(call(fetchImpl, 0).init.body as string) as { clientOrderId: string };
    const second = JSON.parse(call(fetchImpl, 1).init.body as string) as { clientOrderId: string };
    expect(first.clientOrderId).toBe('id-1');
    expect(second.clientOrderId).toBe('id-1');
  });

  it('GET /v1/paper/orders encodes status and cursor', async () => {
    const fetchImpl = vi
      .fn()
      .mockResolvedValue(jsonResponse(200, { orders: [order], nextCursor: 'c2' }));
    const out = await make(fetchImpl).listOrders({ status: 'open', cursor: 'c1' });
    expect(out.nextCursor).toBe('c2');
    expect(call(fetchImpl).url).toBe(`${BASE}/v1/paper/orders?status=open&cursor=c1`);
  });

  it('GET /v1/paper/orders without params has no query string', async () => {
    const fetchImpl = vi
      .fn()
      .mockResolvedValue(jsonResponse(200, { orders: [], nextCursor: null }));
    await make(fetchImpl).listOrders();
    expect(call(fetchImpl).url).toBe(`${BASE}/v1/paper/orders`);
  });

  it('DELETE /v1/paper/orders/:id escapes the id and returns the order', async () => {
    const canceled = { ...order, status: 'CANCELED' as const, cancelReason: 'user' };
    const fetchImpl = vi.fn().mockResolvedValue(jsonResponse(200, canceled));
    const out = await make(fetchImpl).cancelOrder('a/b');
    expect(out.status).toBe('CANCELED');
    const c = call(fetchImpl);
    expect(c.url).toBe(`${BASE}/v1/paper/orders/a%2Fb`);
    expect(c.init.method).toBe('DELETE');
  });

  it('GET /v1/paper/fills encodes the cursor', async () => {
    const fetchImpl = vi
      .fn()
      .mockResolvedValue(jsonResponse(200, { fills: [fill], nextCursor: null }));
    const out = await make(fetchImpl).listFills({ cursor: 'x' });
    expect(out.fills).toHaveLength(1);
    expect(call(fetchImpl).url).toBe(`${BASE}/v1/paper/fills?cursor=x`);
  });

  it('GET /v1/paper/activity sends after and limit, including after=0', async () => {
    const fetchImpl = vi.fn().mockResolvedValue(jsonResponse(200, { entries: [], nextCursor: 0 }));
    const out = await make(fetchImpl).getActivity({ after: 0, limit: 100 });
    expect(out.nextCursor).toBe(0);
    expect(call(fetchImpl).url).toBe(`${BASE}/v1/paper/activity?after=0&limit=100`);
  });

  it('GET /v1/paper/activity with no params omits the query', async () => {
    const fetchImpl = vi.fn().mockResolvedValue(jsonResponse(200, { entries: [], nextCursor: 0 }));
    await make(fetchImpl).getActivity();
    expect(call(fetchImpl).url).toBe(`${BASE}/v1/paper/activity`);
  });

  it('GET /v1/paper/equity encodes the range', async () => {
    const fetchImpl = vi
      .fn()
      .mockResolvedValue(
        jsonResponse(200, { points: [{ takenAt: '2026-10-06T08:00:00Z', equity: '10000.00' }] }),
      );
    const out = await make(fetchImpl).getEquity({
      from: '2026-10-01T00:00:00Z',
      to: '2026-10-06T00:00:00Z',
    });
    expect(out.points[0]?.equity).toBe('10000.00');
    const url = new URL(call(fetchImpl).url);
    expect(url.pathname).toBe('/v1/paper/equity');
    expect(url.searchParams.get('from')).toBe('2026-10-01T00:00:00Z');
    expect(url.searchParams.get('to')).toBe('2026-10-06T00:00:00Z');
  });

  it('GET /v1/paper/rules/:symbol escapes the symbol and returns the rules', async () => {
    const rules: PaperSymbolRules = {
      symbol: 'BTCUSDT',
      baseAsset: 'BTC',
      quoteAsset: 'USDT',
      tickSize: '0.01',
      stepSize: '0.00001',
      minQty: '0.00001',
      maxQty: '9000',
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
    const fetchImpl = vi.fn().mockImplementation(async () => jsonResponse(200, rules));
    const out = await make(fetchImpl).getSymbolRules('BTCUSDT');
    expect(out).toEqual(rules);
    const c = call(fetchImpl);
    expect(c.url).toBe(`${BASE}/v1/paper/rules/BTCUSDT`);
    expect(c.init.method).toBeUndefined();
    expect(c.headers.get('authorization')).toBe('Bearer tok');

    await make(fetchImpl).getSymbolRules('币安人生USDT');
    expect(call(fetchImpl, 1).url).toBe(
      `${BASE}/v1/paper/rules/${encodeURIComponent('币安人生USDT')}`,
    );
  });

  it('surfaces an untradable symbol as PAPER_SYMBOL_UNAVAILABLE', async () => {
    const fetchImpl = vi.fn().mockResolvedValue(
      jsonResponse(400, {
        error: {
          code: 'PAPER_SYMBOL_UNAVAILABLE',
          message: 'symbol "NOPEUSDT" is not available for paper trading',
        },
      }),
    );
    const err = await make(fetchImpl)
      .getSymbolRules('NOPEUSDT')
      .catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect((err as ApiError).status).toBe(400);
    expect((err as ApiError).code).toBe('PAPER_SYMBOL_UNAVAILABLE');
  });

  it('parses the error envelope, keeping code, message and details', async () => {
    const fetchImpl = vi.fn().mockResolvedValue(
      jsonResponse(400, {
        error: {
          code: 'PAPER_MIN_NOTIONAL',
          message: 'order value below minimum',
          details: { minNotional: '5.00' },
        },
      }),
    );
    const err = await make(fetchImpl)
      .placeOrder({ symbol: 'BTCUSDT', side: 'BUY', type: 'MARKET', quantity: '0.00001' })
      .catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ApiError);
    const apiError = err as ApiError;
    expect(apiError.status).toBe(400);
    expect(apiError.code).toBe('PAPER_MIN_NOTIONAL');
    expect(apiError.message).toBe('order value below minimum');
    expect(apiError.details).toEqual({ minNotional: '5.00' });
  });

  it('surfaces 404 (feature flag off) as an ApiError with status 404', async () => {
    const fetchImpl = vi
      .fn()
      .mockResolvedValue(new Response('404 page not found', { status: 404 }));
    const err = await make(fetchImpl)
      .getAccount()
      .catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect((err as ApiError).status).toBe(404);
    expect((err as ApiError).code).toBe('http_error');
  });

  it('surfaces 409 PAPER_PRICE_UNAVAILABLE', async () => {
    const fetchImpl = vi
      .fn()
      .mockResolvedValue(
        jsonResponse(409, { error: { code: 'PAPER_PRICE_UNAVAILABLE', message: 'no price' } }),
      );
    const err = await make(fetchImpl)
      .placeOrder({ symbol: 'BTCUSDT', side: 'BUY', type: 'MARKET', quantity: '1' })
      .catch((e: unknown) => e);
    expect((err as ApiError).status).toBe(409);
    expect((err as ApiError).code).toBe('PAPER_PRICE_UNAVAILABLE');
  });

  it('POST /v1/paper/orders sends the trigger fields of a stop order unchanged', async () => {
    const stop: PaperOrder = {
      ...order,
      side: 'SELL',
      type: 'STOP_LOSS_LIMIT',
      stopPrice: '95.00',
      trailingDelta: 100,
      isWorking: false,
      workingTime: null,
    };
    const fetchImpl = vi.fn().mockResolvedValue(jsonResponse(201, { order: stop, fill: null }));
    const out = await make(fetchImpl).placeOrder({
      symbol: 'BTCUSDT',
      side: 'SELL',
      type: 'STOP_LOSS_LIMIT',
      quantity: '1',
      price: '94.00',
      stopPrice: '95.00',
      trailingDelta: 100,
      clientOrderId: 'stop-1',
    });
    expect(out.order.isWorking).toBe(false);
    const body = JSON.parse(call(fetchImpl).init.body as string) as Record<string, unknown>;
    expect(body).toEqual({
      symbol: 'BTCUSDT',
      side: 'SELL',
      type: 'STOP_LOSS_LIMIT',
      quantity: '1',
      price: '94.00',
      stopPrice: '95.00',
      trailingDelta: 100,
      clientOrderId: 'stop-1',
    });
  });

  it('POST /v1/paper/orderList/oco generates a listClientOrderId once and reuses it', async () => {
    const list: PaperOrderList = {
      simulated: true,
      orderListId: 'list_1',
      listClientOrderId: 'gen-1',
      contingencyType: 'OCO',
      listStatusType: 'EXEC_STARTED',
      listOrderStatus: 'EXECUTING',
      symbol: 'BTCUSDT',
      orders: [order, order],
      createdAt: '2026-10-06T08:00:00Z',
      updatedAt: '2026-10-06T08:00:00Z',
    };
    const fetchImpl = vi
      .fn()
      .mockResolvedValueOnce(
        jsonResponse(429, { error: { code: 'rate_limited', message: 'slow' } }),
      )
      .mockResolvedValueOnce(jsonResponse(201, list));
    const ids = vi.fn().mockReturnValueOnce('gen-1').mockReturnValueOnce('gen-2');
    const client = new PaperClient({
      getToken: async () => 'tok',
      baseUrl: BASE,
      fetchImpl,
      sleep: async () => {},
      idGenerator: ids,
    });
    const out = await client.placeOco({
      symbol: 'BTCUSDT',
      side: 'SELL',
      quantity: '1',
      price: '110.00',
      stopPrice: '95.00',
      stopLimitPrice: '94.50',
    });
    expect(out.listOrderStatus).toBe('EXECUTING');
    expect(fetchImpl).toHaveBeenCalledTimes(2);
    for (const n of [0, 1]) {
      const c = call(fetchImpl, n);
      expect(c.url).toBe(`${BASE}/v1/paper/orderList/oco`);
      expect(c.init.method).toBe('POST');
      expect(JSON.parse(c.init.body as string)).toEqual({
        symbol: 'BTCUSDT',
        side: 'SELL',
        quantity: '1',
        price: '110.00',
        stopPrice: '95.00',
        stopLimitPrice: '94.50',
        listClientOrderId: 'gen-1',
      });
    }
    expect(ids).toHaveBeenCalledTimes(1);
  });

  it('DELETE /v1/paper/orderList/:id escapes the id and returns the list', async () => {
    const fetchImpl = vi
      .fn()
      .mockResolvedValue(jsonResponse(200, { orderListId: 'a/b', listStatusType: 'ALL_DONE' }));
    const out = await make(fetchImpl).cancelOrderList('a/b');
    expect(out.listStatusType).toBe('ALL_DONE');
    const c = call(fetchImpl);
    expect(c.url).toBe(`${BASE}/v1/paper/orderList/a%2Fb`);
    expect(c.init.method).toBe('DELETE');
  });

  it('throws when signed out without calling fetch', async () => {
    const fetchImpl = vi.fn();
    const client = new PaperClient({ getToken: async () => null, baseUrl: BASE, fetchImpl });
    await expect(client.getAccount()).rejects.toThrow('not signed in');
    expect(fetchImpl).not.toHaveBeenCalled();
  });
});
