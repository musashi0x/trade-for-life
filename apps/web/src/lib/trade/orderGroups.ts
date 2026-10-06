import type { PaperOrder } from '@trade-for-life/contracts';
import { formatPrice } from '@/lib/paper/decimal';
import { bipsToPercent } from './orderMath';

/** A row of the Open orders table: a standalone order, or both legs of one OCO list. */
export type OpenOrderItem =
  | { kind: 'order'; order: PaperOrder }
  | { kind: 'oco'; listId: string; legs: PaperOrder[] };

/**
 * Groups OCO legs by `orderListId` so the table shows one list with one cancel action. Items
 * keep the order the server sent (a list sits where its first leg did); within a list the stop
 * leg comes first, matching the server's list responses.
 */
export function groupOpenOrders(orders: readonly PaperOrder[]): OpenOrderItem[] {
  const items: OpenOrderItem[] = [];
  const lists = new Map<string, { kind: 'oco'; listId: string; legs: PaperOrder[] }>();
  for (const order of orders) {
    if (!order.orderListId) {
      items.push({ kind: 'order', order });
      continue;
    }
    let list = lists.get(order.orderListId);
    if (!list) {
      list = { kind: 'oco', listId: order.orderListId, legs: [] };
      lists.set(order.orderListId, list);
      items.push(list);
    }
    list.legs.push(order);
  }
  for (const list of lists.values()) {
    list.legs.sort((a, b) => stopFirst(a) - stopFirst(b));
  }
  return items;
}

const stopFirst = (o: PaperOrder) => (o.type === 'STOP_LOSS_LIMIT' || o.type === 'TAKE_PROFIT_LIMIT' ? 0 : 1);

/**
 * The trigger condition of a stop order as Binance words it (`≤ 95.00`, `≥ 105.00`), with the
 * trailing distance and, once tracking has started, the extreme it trails from (the high for a
 * SELL, the low for a BUY). A stop-loss
 * SELL and a take-profit BUY trigger as the price falls; the other two as it rises. Null for
 * orders without a trigger.
 */
export function triggerText(order: PaperOrder): string | null {
  const isStop = order.type === 'STOP_LOSS_LIMIT' || order.type === 'TAKE_PROFIT_LIMIT';
  if (!isStop) return null;
  const falling = (order.type === 'STOP_LOSS_LIMIT') === (order.side === 'SELL');
  const parts: string[] = [];
  if (order.stopPrice) {
    parts.push(
      order.trailingDelta !== null
        ? `activates at ${formatPrice(order.stopPrice)}`
        : `${falling ? '≤' : '≥'} ${formatPrice(order.stopPrice)}`,
    );
  }
  if (order.trailingDelta !== null) {
    const trail = `trail ${bipsToPercent(order.trailingDelta)}%`;
    const extreme = order.trailingExtreme
      ? ` off ${order.side === 'SELL' ? 'high' : 'low'} ${formatPrice(order.trailingExtreme)}`
      : '';
    parts.unshift(`${trail}${extreme}`);
  }
  return parts.join(', ') || null;
}
