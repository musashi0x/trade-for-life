import type { PaperErrorCode } from '@trade-for-life/contracts';
import { ApiError } from '@/lib/api/marketData';

/**
 * User-facing text for every code the paper endpoints return.
 *
 * `satisfies Record<PaperErrorCode, string>` makes a code added to the contract fail the
 * typecheck here until it has a message, instead of falling through to raw server text.
 * For the codes in `SERVER_MESSAGE_CODES` this is only the fallback for an empty server message.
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
  PAPER_WOULD_TRIGGER_IMMEDIATELY:
    'The stop price would trigger immediately at the current price. Move it to the other side of the market.',
  PAPER_WOULD_MATCH_IMMEDIATELY:
    'A post-only order must not match right away. Move the price so the order rests on the book.',
  PAPER_INVALID_STOP_PRICE:
    'The stop price is not valid for this symbol. Check it is above zero and on the tick size.',
  PAPER_INVALID_TRAILING_DELTA: 'The trailing delta is outside the range this symbol allows.',
  PAPER_INVALID_OCO_PRICES:
    'The OCO prices are on the wrong sides of the market. The limit price and the stop price must sit on opposite sides of the current price.',
  PAPER_DEPOSIT_LIMIT: 'That top-up is above the allowed amount for your account.',
  PAPER_FUTURES_SYMBOL_UNAVAILABLE:
    'That symbol is not available for paper futures. Use a Binance USDT perpetual such as BTCUSDT.',
  PAPER_FUTURES_INSUFFICIENT_MARGIN:
    'Not enough margin. Transfer USDT to the futures wallet, lower the size, or raise the leverage.',
  PAPER_FUTURES_REDUCE_ONLY_REJECTED:
    'A reduce-only order must close part of an open position on the opposite side.',
  PAPER_FUTURES_LEVERAGE_NOT_ALLOWED:
    'That position is too large for this leverage. Lower the leverage or the size.',
  PAPER_FUTURES_LEVERAGE_LOCKED:
    'Leverage can only change while the symbol has no open position and no open orders.',
  PAPER_FUTURES_MARGIN_REDUCE_LIMIT: 'That much margin cannot be removed from the position.',
  PAPER_TRANSFER_INSUFFICIENT: 'That amount is not free to transfer.',
  PAPER_INVALID_BOT_CONFIG: 'That bot setting is out of range.',
  PAPER_BACKTEST_BUSY: 'The backtest cannot run right now. Try again in a minute.',
} as const satisfies Record<PaperErrorCode, string>;

/**
 * Codes whose server message names the exact value and the limit it broke, for example
 * "order value 1 USDT is below the minimum 5 USDT". That beats any static line, so these show
 * the server's text and keep the static text only for an empty message.
 */
const SERVER_MESSAGE_CODES: ReadonlySet<PaperErrorCode> = new Set<PaperErrorCode>([
  'PAPER_MIN_NOTIONAL',
  'PAPER_INVALID_PRICE',
  'PAPER_INVALID_QUANTITY',
  'PAPER_WOULD_TRIGGER_IMMEDIATELY',
  'PAPER_WOULD_MATCH_IMMEDIATELY',
  'PAPER_INVALID_STOP_PRICE',
  'PAPER_INVALID_TRAILING_DELTA',
  'PAPER_INVALID_OCO_PRICES',
  'PAPER_DEPOSIT_LIMIT',
  'PAPER_FUTURES_INSUFFICIENT_MARGIN',
  'PAPER_FUTURES_LEVERAGE_NOT_ALLOWED',
  'PAPER_FUTURES_MARGIN_REDUCE_LIMIT',
  'PAPER_TRANSFER_INSUFFICIENT',
  'PAPER_INVALID_BOT_CONFIG',
  // Says whether a run is already going or candle history is still loading.
  'PAPER_BACKTEST_BUSY',
]);

const GENERIC = 'Something went wrong. Try again.';

export function isPaperErrorCode(code: string): code is PaperErrorCode {
  return Object.hasOwn(PAPER_ERROR_MESSAGES, code);
}

/** Whether `describePaperError` shows the server's own message for this code. */
export function showsServerMessage(code: PaperErrorCode): boolean {
  return SERVER_MESSAGE_CODES.has(code);
}

/**
 * Turns any failure from the paper client into one sentence for the screen.
 *
 * Validation codes show the server's message, which carries the numbers; other known
 * `PAPER_*` codes get their own text. The one non-`PAPER_` case worth naming is a 404 on
 * cancel (the order id is unknown). Everything else falls back to the server's message, which
 * the API writes for people, or a generic line.
 */
export function describePaperError(error: unknown): string {
  if (error instanceof ApiError) {
    if (isPaperErrorCode(error.code)) {
      const serverText = error.message.trim();
      if (showsServerMessage(error.code) && serverText) return asSentence(serverText);
      return PAPER_ERROR_MESSAGES[error.code];
    }
    if (error.status === 404) return 'That order was not found.';
    if (error.status === 429) return 'Too many requests. Wait a moment and try again.';
    return error.message || GENERIC;
  }
  if (error instanceof Error && error.message) return error.message;
  return GENERIC;
}

/**
 * The API writes rejection messages in Go's style: lowercase, no final stop. Shown on their
 * own they should read as a sentence like the static messages beside them.
 */
function asSentence(text: string): string {
  const capitalised = text.charAt(0).toUpperCase() + text.slice(1);
  return /[.!?]$/.test(capitalised) ? capitalised : `${capitalised}.`;
}
