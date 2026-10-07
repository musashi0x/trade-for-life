import { describe, expect, it } from 'vitest';
import type { PaperOrder } from '@trade-for-life/contracts';
import { groupOpenOrders, triggerText } from './orderGroups';

function order(over: Partial<PaperOrder>): PaperOrder {
  return {
    simulated: true,
    id: 'o',
    clientOrderId: 'c',
    symbol: 'BTCUSDT',
    side: 'SELL',
    type: 'LIMIT',
    price: '100',
    quantity: '1',
    quoteQuantity: null,
    status: 'NEW',
    cancelReason: null,
    acceptedAt: '2026-10-06T00:00:00Z',
    updatedAt: '2026-10-06T00:00:00Z',
    stopPrice: null,
    trailingDelta: null,
    trailingTime: null,
    trailingExtreme: null,
    isWorking: true,
    workingTime: 0,
    orderListId: null,
    expiryReason: null,
    ...over,
  };
}

describe('groupOpenOrders', () => {
  it('folds OCO legs into one item where the first leg was, stop leg first', () => {
    const items = groupOpenOrders([
      order({ id: 'a' }),
      order({ id: 'maker', type: 'LIMIT_MAKER', orderListId: 'L1' }),
      order({ id: 'b' }),
      order({ id: 'stop', type: 'STOP_LOSS_LIMIT', orderListId: 'L1', isWorking: false }),
    ]);
    expect(items.map((i) => (i.kind === 'order' ? i.order.id : i.listId))).toEqual(['a', 'L1', 'b']);
    const list = items[1];
    expect(list?.kind === 'oco' && list.legs.map((l) => l.id)).toEqual(['stop', 'maker']);
  });
});

describe('triggerText', () => {
  it('words the trigger direction like Binance', () => {
    expect(triggerText(order({ type: 'STOP_LOSS_LIMIT', side: 'SELL', stopPrice: '95' }))).toBe('≤ 95.00');
    expect(triggerText(order({ type: 'STOP_LOSS_LIMIT', side: 'BUY', stopPrice: '105' }))).toBe('≥ 105.00');
    expect(triggerText(order({ type: 'TAKE_PROFIT_LIMIT', side: 'SELL', stopPrice: '105' }))).toBe('≥ 105.00');
    expect(triggerText(order({ type: 'TAKE_PROFIT_LIMIT', side: 'BUY', stopPrice: '95' }))).toBe('≤ 95.00');
  });

  it('shows trailing distance, extreme and activation price', () => {
    expect(
      triggerText(
        order({ type: 'STOP_LOSS_LIMIT', side: 'SELL', trailingDelta: 125, trailingExtreme: '101.5' }),
      ),
    ).toBe('trail 1.25% off high 101.50');
    expect(
      triggerText(order({ type: 'TAKE_PROFIT_LIMIT', side: 'SELL', trailingDelta: 100, stopPrice: '110' })),
    ).toBe('trail 1.00%, activates at 110.00');
  });

  it('is null for orders without a trigger', () => {
    expect(triggerText(order({ type: 'LIMIT' }))).toBeNull();
  });
});
