import type {
  MarketSignal,
  SignalBotDecision,
  SignalBotSymbolScope,
} from '@trade-for-life/contracts';

/** How long after detection a signal may still be waiting for the bot's next poll (every 5s). */
export const PENDING_MS = 60_000;

/** Why a signal has no decision, as far as stored data can tell. */
export type TraceLabel = 'PENDING' | 'OLDER_THAN_LOADED' | 'NOT_ON_WATCHLIST' | 'NOT_APPLIED';

export const TRACE_LABEL_TEXT: Record<TraceLabel, string> = {
  PENDING: 'Pending',
  OLDER_THAN_LOADED: 'Older than loaded decisions',
  NOT_ON_WATCHLIST: 'Not on watchlist (now)',
  NOT_APPLIED: 'Not applied',
};

export const TRACE_LABEL_HINT: Record<TraceLabel, string> = {
  PENDING: 'Detected in the last minute; the bot may not have polled it yet.',
  OLDER_THAN_LOADED: 'Its decision may be on a page not loaded yet. Load older decisions.',
  NOT_ON_WATCHLIST:
    'The bot follows the watchlist and this symbol is not on it now. It may have been when the signal came.',
  NOT_APPLIED:
    'No decision: the bot was off, set to another timeframe, or not started yet when this signal came.',
};

export type TraceRow =
  | { signal: MarketSignal; decision: SignalBotDecision }
  | { signal: MarketSignal; label: TraceLabel };

export interface TraceContext {
  scope: SignalBotSymbolScope;
  /** The user's current watchlist symbols. */
  watchlist: ReadonlySet<string>;
  now: number;
  /** True while older decision pages remain to load. */
  hasMoreDecisions: boolean;
}

/** True when the API serves decisions with `eventId`, which the join needs. */
export function decisionsCarryEventId(decisions: readonly SignalBotDecision[]): boolean {
  return decisions.every((d) => typeof d.eventId === 'string' && d.eventId !== '');
}

/**
 * Matches each signal to the user's decision for it by event id. An unmatched signal gets one
 * label; "can't know yet" labels come before any guess about the cause.
 */
export function traceSignals(
  signals: readonly MarketSignal[],
  decisions: readonly SignalBotDecision[],
  ctx: TraceContext,
): TraceRow[] {
  const byEvent = new Map(decisions.map((d) => [d.eventId, d]));
  const oldestDecision = decisions.reduce(
    (min, d) => Math.min(min, Date.parse(d.createdAt)),
    Number.POSITIVE_INFINITY,
  );
  return signals.map((signal) => {
    const decision = byEvent.get(signal.eventId);
    if (decision) return { signal, decision };
    const detected = Date.parse(signal.detectedAt);
    if (ctx.now - detected < PENDING_MS) return { signal, label: 'PENDING' };
    if (ctx.hasMoreDecisions && detected < oldestDecision) {
      return { signal, label: 'OLDER_THAN_LOADED' };
    }
    if (ctx.scope === 'WATCHLIST' && !ctx.watchlist.has(signal.symbol)) {
      return { signal, label: 'NOT_ON_WATCHLIST' };
    }
    return { signal, label: 'NOT_APPLIED' };
  });
}
