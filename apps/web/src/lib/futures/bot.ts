import type {
  DecimalString,
  PaperFuturesOrder,
  PaperFuturesPosition,
  SignalBotBacktestCloseKind,
  SignalBotCloseKind,
  SignalBotConfig,
  SignalBotConfigRequest,
  SignalBotDecisionReason,
  SignalBotDecisionStatus,
  SignalBotDirection,
  SignalBotOnOpposite,
  SignalBotSymbolScope,
  SignalBotTrailingStop,
} from '@trade-for-life/contracts';
import {
  add,
  cmp,
  divFloor,
  isPositive,
  mul,
  parseFixed,
  sub,
  toPlain,
  ZERO,
  type Fixed,
} from '@/lib/trade/fixed';

/** A choice in one of the bot's option pickers, with the sentence that explains it. */
export interface BotOption<T extends string> {
  value: T;
  label: string;
  hint: string;
}

export const BOT_TIMEFRAMES: readonly BotOption<SignalBotConfig['timeframe']>[] = [
  { value: '5m', label: '5m', hint: 'Scalping: many signals and the most noise. Pair it with the filters.' },
  { value: '15m', label: '15m', hint: 'Intraday: frequent signals; works well with the EMA7 trailing stop.' },
  { value: '1h', label: '1h', hint: 'More signals, shorter holds, more noise.' },
  { value: '4h', label: '4h', hint: 'A balance of signal count and reliability.' },
  { value: '1d', label: '1d', hint: 'Few signals; positions can stay open for days.' },
];

export const BOT_SCOPES: readonly BotOption<SignalBotSymbolScope>[] = [
  { value: 'WATCHLIST', label: 'Watchlist', hint: 'Only symbols on your watchlist.' },
  {
    value: 'ALL',
    label: 'All perpetuals',
    hint: 'Every USDT perpetual. Expect many skipped signals in the log once max positions is reached.',
  },
];

export const BOT_DIRECTIONS: readonly BotOption<SignalBotDirection>[] = [
  { value: 'BOTH', label: 'Long & short', hint: 'Long on an up cross, short on a down cross.' },
  { value: 'LONG', label: 'Long only', hint: 'Down crosses never open a short.' },
  { value: 'SHORT', label: 'Short only', hint: 'Up crosses never open a long.' },
];

export const BOT_OPPOSITES: readonly BotOption<SignalBotOnOpposite>[] = [
  {
    value: 'REVERSE',
    label: 'Reverse',
    hint: 'Close the position and open the other side. Into a filtered direction it only closes.',
  },
  { value: 'CLOSE', label: 'Close only', hint: 'Close the position and wait for the next signal.' },
  { value: 'IGNORE', label: 'Keep', hint: 'Leave the position to its stop-loss and take-profit.' },
];

export const BOT_TRAILING: readonly BotOption<SignalBotTrailingStop>[] = [
  { value: 'OFF', label: 'Fixed', hint: 'The stop-loss stays at its entry distance.' },
  {
    value: 'EMA7',
    label: 'Trail EMA7',
    hint: 'At each candle close the stop moves to EMA7 if that locks in more; a close beyond EMA7 exits at market.',
  },
];

export const BOT_BOLLINGER: readonly BotOption<'OFF' | 'ON'>[] = [
  { value: 'OFF', label: 'Off', hint: 'Every confirmed crossover may open a position.' },
  {
    value: 'ON',
    label: 'Middle band',
    hint: 'Long only when the confirm close is at or above the Bollinger middle band (20), short at or below it.',
  },
];

export const BOT_STATUS_TEXT: Record<SignalBotDecisionStatus, string> = {
  OPENED: 'Opened',
  REVERSED: 'Reversed',
  CLOSED: 'Closed',
  SKIPPED: 'Skipped',
  FAILED: 'Failed',
};

export const BOT_REASON_TEXT: Record<SignalBotDecisionReason, string> = {
  STALE_SIGNAL: 'Signal too old when the bot saw it',
  SAME_DIRECTION: 'Already holding this direction',
  MANUAL_EXPOSURE: 'You have your own position or order on this symbol',
  NOT_PERPETUAL: 'No USDT perpetual for this symbol',
  MAX_POSITIONS: 'Maximum bot positions open',
  PRICE_UNAVAILABLE: 'No fresh futures price',
  STOP_BEYOND_LIQUIDATION: 'Stop-loss would sit past liquidation',
  BELOW_MIN_NOTIONAL: 'Position size below the symbol minimum',
  WALLET_UNFUNDED: 'Not enough USDT in the futures wallet',
  EXIT_WOULD_TRIGGER: 'Price moved past an exit; position closed at market',
  REJECTED: 'Order refused',
  DIRECTION_FILTERED: 'Direction turned off in the settings',
  OPPOSITE_IGNORED: 'Opposite signal kept the position (setting)',
  ENTRY_FILTERED: 'Entry filter not met (Bollinger or volume)',
};

export const BOT_CLOSE_KIND_TEXT: Record<SignalBotCloseKind, string> = {
  STOP_LOSS: 'Stop-loss',
  TAKE_PROFIT: 'Take-profit',
  REVERSED: 'Reversed',
  SIGNAL_CLOSE: 'Opposite signal',
  MANUAL: 'Closed by you',
  LIQUIDATED: 'Liquidated',
  DELISTED: 'Delisted',
  TRAILING_STOP: 'Trailing stop',
};

export const BOT_BACKTEST_CLOSE_TEXT: Record<SignalBotBacktestCloseKind, string> = {
  STOP_LOSS: 'Stop-loss',
  TAKE_PROFIT: 'Take-profit',
  REVERSAL: 'Reversed',
  SIGNAL_CLOSE: 'Opposite signal',
  OPEN: 'Still open',
};

/**
 * The configuration with the options an API older than them does not send filled in with the
 * behaviour it has: both directions, the watchlist, reverse, no entry filter, a fixed stop.
 */
export function withBotDefaults(c: SignalBotConfig): SignalBotConfig {
  return {
    ...c,
    direction: c.direction ?? 'BOTH',
    symbolScope: c.symbolScope ?? 'WATCHLIST',
    onOpposite: c.onOpposite ?? 'REVERSE',
    entryBollinger: c.entryBollinger ?? false,
    minVolumeRatio: c.minVolumeRatio ?? '0',
    trailingStop: c.trailingStop ?? 'OFF',
  };
}

/** The form's state: the request with the integer fields kept as typed. */
export type BotDraft = Omit<SignalBotConfigRequest, 'leverage' | 'maxPositions'> & {
  leverage: string;
  maxPositions: string;
};

export function toBotDraft(c: SignalBotConfig): BotDraft {
  return {
    enabled: c.enabled,
    timeframe: c.timeframe,
    marginUsdt: c.marginUsdt,
    leverage: String(c.leverage),
    maxPositions: String(c.maxPositions),
    stopLossPct: c.stopLossPct,
    takeProfitPct: c.takeProfitPct,
    direction: c.direction,
    symbolScope: c.symbolScope,
    onOpposite: c.onOpposite,
    entryBollinger: c.entryBollinger,
    minVolumeRatio: c.minVolumeRatio,
    trailingStop: c.trailingStop,
  };
}

export function toBotRequest(d: BotDraft): SignalBotConfigRequest {
  return { ...d, leverage: Number(d.leverage), maxPositions: Number(d.maxPositions) };
}

/**
 * The first-tier maintenance rate (percent) of the server's conservative fallback bracket.
 * Save checks the stop-loss against it; the bot checks again with each symbol's own bracket.
 */
export const BOT_FALLBACK_MAINT_PCT = '2.5';

/** What one bot position risks with these settings, before fees and slippage. Null: input incomplete. */
export interface BotRisk {
  /** Margin × leverage. */
  notional: DecimalString | null;
  /** Margin × max positions: the most the bot can tie up. */
  maxMargin: DecimalString | null;
  lossAtStop: DecimalString | null;
  profitAtTarget: DecimalString | null;
  /** Take-profit over stop-loss. */
  rewardRisk: DecimalString | null;
  /** The adverse move, in percent, that liquidates a position at this leverage (fallback bracket). */
  liquidationPct: DecimalString | null;
  /** False when the stop-loss sits at or past liquidation, which the server refuses. */
  stopInsideLiquidation: boolean | null;
}

const HUNDRED = parseFixed('100')!;

function int(value: string): Fixed | null {
  return /^\d+$/.test(value.trim()) && Number(value) > 0 ? parseFixed(value.trim()) : null;
}

function positive(value: string): Fixed | null {
  const x = parseFixed(value.trim());
  return x && isPositive(x) ? x : null;
}

/** The risk preview beside the bot form. Mirrors `signalbot.LiquidationLimitPct` on the server. */
export function botRisk(
  d: Pick<BotDraft, 'marginUsdt' | 'leverage' | 'maxPositions' | 'stopLossPct' | 'takeProfitPct'>,
): BotRisk {
  const margin = positive(d.marginUsdt);
  const leverage = int(d.leverage);
  const count = int(d.maxPositions);
  const sl = positive(d.stopLossPct);
  const tp = positive(d.takeProfitPct);
  const notional = margin && leverage ? mul(margin, leverage) : null;
  const liq = leverage
    ? sub(divFloor(HUNDRED, leverage, 4), parseFixed(BOT_FALLBACK_MAINT_PCT)!)
    : null;
  const share = (pct: Fixed | null) =>
    notional && pct ? toPlain(divFloor(mul(notional, pct), HUNDRED, 4)) : null;
  return {
    notional: notional && toPlain(notional),
    maxMargin: margin && count ? toPlain(mul(margin, count)) : null,
    lossAtStop: share(sl),
    profitAtTarget: share(tp),
    rewardRisk: sl && tp ? toPlain(divFloor(tp, sl, 2)) : null,
    liquidationPct: liq && toPlain(liq),
    stopInsideLiquidation: liq && sl ? cmp(sl, liq) < 0 : null,
  };
}

/** An open position the bot holds, with the trigger prices of its open exits. */
export interface BotPosition {
  position: PaperFuturesPosition;
  stopPrice: DecimalString | null;
  takeProfitPrice: DecimalString | null;
}

/**
 * The open positions that carry a bot exit (an open order whose clientOrderId starts with
 * `bot-`, as the server marks them). Unlike matching decisions, this does not depend on how many
 * decisions are loaded. A bot position whose exits are momentarily missing (the worker re-places
 * them on its next tick) is left out until they are back.
 */
export function botPositions(
  positions: readonly PaperFuturesPosition[],
  openOrders: readonly PaperFuturesOrder[],
): BotPosition[] {
  const out: BotPosition[] = [];
  for (const position of positions) {
    const exits = openOrders.filter(
      (o) => o.symbol === position.symbol && o.clientOrderId.startsWith('bot-'),
    );
    if (exits.length === 0) continue;
    const price = (type: PaperFuturesOrder['type']) =>
      exits.find((o) => o.type === type)?.stopPrice ?? null;
    out.push({
      position,
      stopPrice: price('STOP_MARKET'),
      takeProfitPrice: price('TAKE_PROFIT_MARKET'),
    });
  }
  return out;
}

/** Count and summed unrealized PnL of the given positions. */
export function openPnl(positions: readonly PaperFuturesPosition[]): {
  count: number;
  pnl: DecimalString;
} {
  return {
    count: positions.length,
    pnl: toPlain(positions.reduce((sum, p) => add(sum, parseFixed(p.unrealizedPnl) ?? ZERO), ZERO)),
  };
}
