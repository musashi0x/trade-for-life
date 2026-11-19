'use client';

/* eslint-disable react-hooks/set-state-in-effect */

import { useCallback, useEffect, useMemo, useState } from 'react';
import type {
  MarketSignal,
  SignalBotConfig,
  SignalBotDecision,
  SignalTimeframe,
} from '@trade-for-life/contracts';
import { Section, errorMessage } from '@/components/admin/AdminShell';
import {
  BotRow,
  BotTable,
  Empty,
  TD,
  directionClass,
  formatWhen,
} from '@/components/futures/BotTables';
import { SECONDARY_BUTTON } from '@/components/trade/ResetAccountDialog';
import { SignalsDisabledError } from '@/lib/api/signalsClient';
import {
  TRACE_LABEL_HINT,
  TRACE_LABEL_TEXT,
  decisionsCarryEventId,
  traceSignals,
} from '@/lib/admin/trace';
import { BOT_REASON_TEXT, BOT_STATUS_TEXT } from '@/lib/futures/bot';
import { formatPrice } from '@/lib/paper/decimal';
import { ErrorLine, LoadOlder, Off, Placeholder, type Loaded, type UserClients } from './parts';

const TIMEFRAMES: readonly SignalTimeframe[] = ['5m', '15m', '1h', '4h', '1d'];
const SIGNAL_PAGE = 100;
const DECISION_PAGE = 100;
/** Decision pages fetched per signal page before the trace says "older than loaded". */
const DECISION_PAGES_PER_LOAD = 5;

const FIELD =
  'rounded-md border border-[var(--color-border-subtle)] bg-[var(--color-desk-field)] px-2 py-1.5 text-[13px] text-[var(--color-text-primary)] outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)]';

interface DecisionPages {
  decisions: SignalBotDecision[];
  next: string | null;
}

/**
 * Recent confirmed crossovers next to what this user's bot did with each one. Joined on the
 * signal's event id, so a match is exact; a signal without a decision gets the most honest label
 * the stored data allows.
 */
export function TraceTab({ clients, bot }: { clients: UserClients; bot: Loaded<SignalBotConfig> }) {
  const [timeframe, setTimeframe] = useState<SignalTimeframe | null>(null);
  const [symbolInput, setSymbolInput] = useState('');
  const [symbol, setSymbol] = useState('');
  const [signals, setSignals] = useState<MarketSignal[] | undefined>(undefined);
  const [signalsNext, setSignalsNext] = useState<string | null>(null);
  const [pages, setPages] = useState<DecisionPages>({ decisions: [], next: null });
  const [watchlist, setWatchlist] = useState<ReadonlySet<string> | null>(null);
  const [signalsOff, setSignalsOff] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [now, setNow] = useState(() => Date.now());

  const tf = timeframe ?? (bot ? (bot.timeframe as SignalTimeframe) : null);

  // Fetches decision pages until they reach back past `oldestMs`, a page cap, or the end.
  const extendDecisions = useCallback(
    async (from: DecisionPages, oldestMs: number, first: boolean): Promise<DecisionPages> => {
      let { decisions, next } = from;
      for (let i = 0; i < DECISION_PAGES_PER_LOAD; i++) {
        const oldest = decisions.at(-1);
        if (!first && (next === null || (oldest && Date.parse(oldest.createdAt) < oldestMs))) break;
        const page = await clients.futures.listBotDecisions({
          before: first ? null : next,
          limit: DECISION_PAGE,
        });
        decisions = first ? page.decisions : [...decisions, ...page.decisions];
        next = page.nextBefore;
        first = false;
      }
      return { decisions, next };
    },
    [clients],
  );

  useEffect(() => {
    if (!tf) return;
    let live = true;
    setSignals(undefined);
    setError(null);
    void (async () => {
      try {
        const [res, wl] = await Promise.all([
          clients.signals.list({
            kind: 'CROSSOVER_CONFIRMED',
            timeframe: tf,
            symbols: symbol ? [symbol] : undefined,
            limit: SIGNAL_PAGE,
          }),
          clients.account.watchlist().catch(() => null),
        ]);
        const oldest = res.signals.at(-1);
        const d = await extendDecisions(
          { decisions: [], next: null },
          oldest ? Date.parse(oldest.detectedAt) : Date.now(),
          true,
        );
        if (!live) return;
        setSignals(res.signals);
        setSignalsNext(res.nextBefore);
        setPages(d);
        // Unknown watchlist: null, so no row is blamed on it.
        setWatchlist(wl ? new Set(wl.symbols) : null);
        if (!wl) setError('Could not load the watchlist, so no row says "not on watchlist".');
        setNow(Date.now());
      } catch (err) {
        if (!live) return;
        if (err instanceof SignalsDisabledError) setSignalsOff(true);
        else setError(errorMessage(err));
        setSignals([]);
      }
    })();
    return () => {
      live = false;
    };
  }, [clients, tf, symbol, extendDecisions]);

  const loadOlderSignals = async () => {
    if (!tf || !signalsNext || !signals) return;
    setBusy(true);
    try {
      const res = await clients.signals.list({
        kind: 'CROSSOVER_CONFIRMED',
        timeframe: tf,
        symbols: symbol ? [symbol] : undefined,
        before: signalsNext,
        limit: SIGNAL_PAGE,
      });
      const all = [...signals, ...res.signals];
      const oldest = all.at(-1);
      setPages(await extendDecisions(pages, oldest ? Date.parse(oldest.detectedAt) : 0, false));
      setSignals(all);
      setSignalsNext(res.nextBefore);
      setNow(Date.now());
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  const loadOlderDecisions = async () => {
    setBusy(true);
    try {
      // One more round of pages, however far back that reaches.
      setPages(await extendDecisions(pages, 0, false));
      setNow(Date.now());
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  const hasEventIds = decisionsCarryEventId(pages.decisions);
  const rows = useMemo(
    () =>
      signals && bot
        ? traceSignals(signals, pages.decisions, {
            scope: watchlist ? bot.symbolScope : 'ALL',
            watchlist: watchlist ?? new Set(),
            now,
            hasMoreDecisions: pages.next !== null,
          })
        : [],
    [signals, bot, pages, watchlist, now],
  );

  if (bot === undefined) return <Placeholder />;
  if (bot === null)
    return <Off>The signal bot is off on this server, so there is nothing to trace.</Off>;
  if (signalsOff) return <Off>The signals feed is off on this server.</Off>;

  const someOlder = rows.some((r) => 'label' in r && r.label === 'OLDER_THAN_LOADED');

  return (
    <Section title="Signal trace">
      <form
        className="mb-3 flex flex-wrap items-end gap-2"
        onSubmit={(e) => {
          e.preventDefault();
          setSymbol(symbolInput.trim().toUpperCase());
        }}
      >
        <label className="text-[12px] text-[var(--color-text-dim)]">
          Timeframe
          <select
            className={`mt-1 block ${FIELD}`}
            value={tf ?? ''}
            onChange={(e) => setTimeframe(e.target.value as SignalTimeframe)}
          >
            {TIMEFRAMES.map((t) => (
              <option key={t} value={t}>
                {t}
                {t === bot.timeframe ? ' (bot)' : ''}
              </option>
            ))}
          </select>
        </label>
        <label className="text-[12px] text-[var(--color-text-dim)]">
          Symbol
          <input
            type="search"
            value={symbolInput}
            onChange={(e) => setSymbolInput(e.target.value)}
            placeholder="BTCUSDT"
            spellCheck={false}
            className={`mt-1 block w-36 uppercase ${FIELD}`}
          />
        </label>
        <button type="submit" className={SECONDARY_BUTTON}>
          Filter
        </button>
        <p className="ml-auto text-[12px] text-[var(--color-text-dim)]">
          Bot follows {bot.symbolScope === 'WATCHLIST' ? 'the watchlist' : 'every symbol'} on{' '}
          {bot.timeframe}, {bot.enabled ? 'running' : 'off'} now
        </p>
      </form>

      <ErrorLine message={error} />
      {signals && signals.length > 0 && !hasEventIds && (
        <p role="status" className="mb-3 text-[13px] text-[var(--color-text-secondary)]">
          The trace needs a newer API: these decisions carry no signal event id, so nothing can be
          matched.
        </p>
      )}

      {signals === undefined ? (
        <Placeholder />
      ) : signals.length === 0 ? (
        <Empty>
          No confirmed crossovers on {tf}
          {symbol ? ` for ${symbol}` : ''}.
        </Empty>
      ) : (
        <BotTable headers={['Detected', 'Symbol', 'Signal', 'Price', 'What happened']}>
          {rows.map((row) => (
            <BotRow key={row.signal.eventId}>
              <td className={TD}>{formatWhen(row.signal.detectedAt)}</td>
              <td className={TD}>{row.signal.symbol}</td>
              <td className={`${TD} ${directionClass(row.signal.direction)}`}>
                {row.signal.direction === 'UP' ? '▲' : '▼'} {row.signal.timeframe}
              </td>
              <td className={TD}>{formatPrice(row.signal.price)}</td>
              <td className={TD}>
                {'decision' in row ? (
                  <span title={row.decision.message ?? undefined}>
                    {BOT_STATUS_TEXT[row.decision.status]}
                    {row.decision.reason && (
                      <span className="ml-1 text-[var(--color-text-dim)]">
                        · {BOT_REASON_TEXT[row.decision.reason]}
                      </span>
                    )}
                  </span>
                ) : hasEventIds ? (
                  <span
                    className="text-[var(--color-text-dim)]"
                    title={TRACE_LABEL_HINT[row.label]}
                  >
                    {TRACE_LABEL_TEXT[row.label]}
                    <span className="sr-only">: {TRACE_LABEL_HINT[row.label]}</span>
                  </span>
                ) : (
                  <span className="text-[var(--color-text-dim)]">—</span>
                )}
              </td>
            </BotRow>
          ))}
        </BotTable>
      )}

      {someOlder && pages.next !== null && (
        <LoadOlder
          onClick={() => void loadOlderDecisions()}
          busy={busy}
          label="Load older decisions"
        />
      )}
      {signalsNext && (
        <LoadOlder onClick={() => void loadOlderSignals()} busy={busy} label="Load older signals" />
      )}
    </Section>
  );
}
