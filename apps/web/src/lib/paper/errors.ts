import type { PaperErrorCode } from '@trade-for-life/contracts';
import { ApiError } from '@/lib/api/marketData';

/**
 * User-facing text for every code the paper endpoints return.
 *
 * `satisfies Record<PaperErrorCode, string>` makes a code added to the contract fail the
 * typecheck here until it has a message, instead of falling through to raw server text.
 */
export const PAPER_ERROR_MESSAGES = {
  PAPER_SYMBOL_UNAVAILABLE:
    'That symbol is not available for paper trading. Use a Binance USDT spot pair such as BTCUSDT.',
  PAPER_INVALID_PRICE:
    'The limit price is not valid for this symbol. Check the price and its tick size, and that it is above zero.',
  PAPER_INVALID_QUANTITY:
    'The quantity or amount is not valid for this symbol. Check the lot size and that it is above zero.',
  PAPER_MIN_NOTIONAL:
    'The order is below the minimum order value for this symbol. Increase the quantity, amount or price.',
  PAPER_INSUFFICIENT_BALANCE:
    'Not enough free balance for this order. Open limit orders lock part of your balance; cancel one or reduce the size.',
  PAPER_PRICE_UNAVAILABLE:
    'There is no fresh price for this symbol right now, so a market order cannot fill. Try again in a moment or use a limit order.',
  PAPER_TOO_MANY_OPEN_ORDERS:
    'You have reached the open order limit. Cancel an open order before placing another.',
  PAPER_ORDER_NOT_OPEN: 'That order is no longer open. It was already filled or canceled.',
  PAPER_INVALID_ORDER:
    'The order is not valid. Check the side, type and that exactly the right size fields are filled in.',
} as const satisfies Record<PaperErrorCode, string>;

const GENERIC = 'Something went wrong. Try again.';

export function isPaperErrorCode(code: string): code is PaperErrorCode {
  return Object.hasOwn(PAPER_ERROR_MESSAGES, code);
}

/**
 * Turns any failure from the paper client into one sentence for the screen.
 *
 * Known `PAPER_*` codes get their own text; the one non-`PAPER_` case worth naming is a
 * 404 on cancel (the order id is unknown). Everything else falls back to the server's
 * message, which the API writes for people, or a generic line.
 */
export function describePaperError(error: unknown): string {
  if (error instanceof ApiError) {
    if (isPaperErrorCode(error.code)) return PAPER_ERROR_MESSAGES[error.code];
    if (error.status === 404) return 'That order was not found.';
    if (error.status === 429) return 'Too many requests. Wait a moment and try again.';
    return error.message || GENERIC;
  }
  if (error instanceof Error && error.message) return error.message;
  return GENERIC;
}
