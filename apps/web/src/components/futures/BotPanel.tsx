'use client';

import { useCallback, useEffect, useState } from 'react';
import type {
  PaperFuturesAccount,
  SignalBotCloseKind,
  SignalBotConfig,
  SignalBotConfigRequest,
  SignalBotDecision,
  SignalBotDecisionReason,
  SignalBotTradesResponse,
} from '@trade-for-life/contracts';
import { ApiError } from '@/lib/api/marketData';
import type { PaperFuturesClient } from '@/lib/api/paperFuturesClient';
import { describePaperError } from '@/lib/paper/errors';
import { decimalSign, formatPrice, formatQuote } from '@/lib/paper/decimal';
import { botUnrealized } from '@/lib/futures/pnl';
import { formatClock } from '@/lib/trade/display';
import { TradeField } from '@/components/trade/TradeField';
import { Select, type SelectOption } from '@/components/ui/Select';
import { BotBacktest } from './BotBacktest';

const TIMEFRAME_OPTIONS: readonly SelectOption<SignalBotConfig['timeframe']>[] = [
  { value: '1h', label: '1h' },
  { value: '4h', label: '4h' },
  { value: '1d', label: '1d' },
];

const CLOSE_KIND_TEXT: Record<SignalBotCloseKind, string> = {
  STOP_LOSS: 'Stop-loss',
  TAKE_PROFIT: 'Take-profit',
  REVERSED: 'Reversed',
  MANUAL: 'Closed by you',
  LIQUIDATED: 'Liquidated',
  DELISTED: 'Delisted',
};

function signedClass(value: string): string {
  const sign = decimalSign(value);
  return sign > 0 ? 'text-[var(--color-bid)]' : sign < 0 ? 'text-[var(--color-ask)]' : 'text-[var(--color-text-primary)]';
}

const TABLE = 'w-full min-w-[44rem] border-collapse text-[12px]';
const TH = 'px-3 py-2 text-left font-normal text-[var(--color-text-dim)]';
const TD = 'px-3 py-1.5 tabular-nums text-[var(--color-text-primary)]';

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
};

/**
 * The signal bot's state for the futures dock. `available` is false while loading and when the
 * server has the bot switched off (404), so the dock can hide the tab.
 */
export function useSignalBot(client: PaperFuturesClient | null) {
  const [config, setConfig] = useState<SignalBotConfig | null>(null);
  const [available, setAvailable] = useState(false);
  const [decisions, setDecisions] = useState<SignalBotDecision[]>([]);
  const [trades, setTrades] = useState<SignalBotTradesResponse | null>(null);

  // null: the bot is switched off on the server (404); undefined: any other failure, kept as is.
  const load = useCallback(async () => {
    if (!client) return undefined;
    try {
      const [cfg, page, closed] = await Promise.all([
        client.getBotConfig(),
        client.listBotDecisions({ limit: 50 }),
        // Optional: an API older than the web serves no trades, and that must not hide the tab.
        client.listBotTrades().catch(() => null),
      ]);
      return { cfg, decisions: page.decisions, trades: closed };
    } catch (err) {
      return err instanceof ApiError && err.status === 404 ? null : undefined;
    }
  }, [client]);

  const apply = useCallback((result: Awaited<ReturnType<typeof load>>) => {
    if (result === undefined) return;
    setAvailable(result !== null);
    if (result) {
      setConfig(result.cfg);
      setDecisions(result.decisions);
      setTrades(result.trades);
    }
  }, []);

  useEffect(() => {
    let live = true;
    void load().then((result) => {
      if (live) apply(result);
    });
    return () => {
      live = false;
    };
  }, [load, apply]);

  const reload = useCallback(async () => apply(await load()), [load, apply]);

  return { available, config, decisions, trades, reload, setConfig };
}

type Draft = Omit<SignalBotConfigRequest, 'leverage' | 'maxPositions'> & { leverage: string; maxPositions: string };

function toDraft(c: SignalBotConfig): Draft {
  return {
    enabled: c.enabled,
    timeframe: c.timeframe,
    marginUsdt: c.marginUsdt,
    leverage: String(c.leverage),
    maxPositions: String(c.maxPositions),
    stopLossPct: c.stopLossPct,
    takeProfitPct: c.takeProfitPct,
  };
}

/** PnL summary, configuration form, decision log and closed trades of the signal bot. */
export function BotPanel({
  client,
  account,
  config,
  decisions,
  trades,
  onSaved,
}: {
  client: PaperFuturesClient | null;
  account: PaperFuturesAccount | null;
  config: SignalBotConfig;
  decisions: readonly SignalBotDecision[];
  trades: SignalBotTradesResponse | null;
  onSaved: (config: SignalBotConfig) => void;
}) {
  const open = botUnrealized(account?.positions ?? [], decisions);
  const [draft, setDraft] = useState<Draft>(() => toDraft(config));
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const set = (patch: Partial<Draft>) => {
    setDraft((d) => ({ ...d, ...patch }));
    setError(null);
  };

  async function save(event: React.FormEvent) {
    event.preventDefault();
    if (!client) return;
    setSaving(true);
    setError(null);
    try {
      const saved = await client.putBotConfig({
        ...draft,
        leverage: Number(draft.leverage),
        maxPositions: Number(draft.maxPositions),
      });
      onSaved(saved);
      setDraft(toDraft(saved));
    } catch (err) {
      setError(describePaperError(err));
    } finally {
      setSaving(false);
    }
  }

  return (
    <div className="flex flex-col gap-4 p-3">
      {trades && (
        <dl className="grid grid-cols-2 gap-3 sm:grid-cols-4">
          <div>
            <dt className="text-[12px] text-[var(--color-text-dim)]">Realized PnL</dt>
            <dd className={`mt-1 text-[16px] font-semibold tabular-nums ${signedClass(trades.summary.netPnl)}`}>
              {formatQuote(trades.summary.netPnl, true)} USDT
            </dd>
            <dd className="text-[11px] text-[var(--color-text-dim)]">after {formatQuote(trades.summary.fees)} USDT fees</dd>
          </div>
          <div>
            <dt className="text-[12px] text-[var(--color-text-dim)]">Unrealized PnL</dt>
            <dd className={`mt-1 text-[16px] font-semibold tabular-nums ${signedClass(open.pnl)}`}>
              {formatQuote(open.pnl, true)} USDT
            </dd>
            <dd className="text-[11px] text-[var(--color-text-dim)]">
              {open.count} open position{open.count === 1 ? '' : 's'}
            </dd>
          </div>
          <div>
            <dt className="text-[12px] text-[var(--color-text-dim)]">Win rate</dt>
            <dd className="mt-1 text-[16px] font-semibold tabular-nums text-[var(--color-text-primary)]">
              {trades.summary.trades > 0 ? `${Math.round((trades.summary.wins / trades.summary.trades) * 100)}%` : '—'}
            </dd>
            <dd className="text-[11px] text-[var(--color-text-dim)]">
              {trades.summary.wins} of {trades.summary.trades} closed
            </dd>
          </div>
        </dl>
      )}
      <form onSubmit={save} noValidate className="flex flex-col gap-3">
        <p className="text-[12px] leading-relaxed text-[var(--color-text-secondary)]">
          Trades confirmed EMA7×EMA25 crossovers on your watchlist in the futures wallet: long on an up cross, short
          on a down cross, each with a stop-loss and take-profit that close the position. An opposite cross reverses
          it. Symbols where you hold your own position or orders are left alone. Fills use the perpetual&apos;s price,
          and stops are checked on 1-second samples, so a fast wick can pass a stop.
        </p>
        <div className="grid grid-cols-1 gap-2 sm:grid-cols-3">
          <div className="flex h-9 items-center gap-2 rounded bg-[var(--color-desk-field)] px-2.5 text-[12px]">
            <span className="text-[var(--color-text-dim)]">Timeframe</span>
            <Select<Draft['timeframe']>
              variant="bare"
              value={draft.timeframe}
              options={TIMEFRAME_OPTIONS}
              onValueChange={(timeframe) => set({ timeframe })}
              label="Timeframe"
              className="ml-auto text-[var(--color-text-primary)]"
            />
          </div>
          <TradeField label="Margin" unit="USDT" value={draft.marginUsdt} onChange={(v) => set({ marginUsdt: v })} />
          <TradeField label="Leverage" unit="×" value={draft.leverage} onChange={(v) => set({ leverage: v })} />
          <TradeField label="Max positions" unit="" value={draft.maxPositions} onChange={(v) => set({ maxPositions: v })} />
          <TradeField label="Stop-loss" unit="%" value={draft.stopLossPct} onChange={(v) => set({ stopLossPct: v })} />
          <TradeField label="Take-profit" unit="%" value={draft.takeProfitPct} onChange={(v) => set({ takeProfitPct: v })} />
        </div>
        <div className="flex items-center justify-between gap-3">
          <label className="flex items-center gap-2 text-[13px] text-[var(--color-text-primary)]">
            <input type="checkbox" checked={draft.enabled} onChange={(e) => set({ enabled: e.target.checked })} />
            Bot enabled
          </label>
          <div aria-live="polite" className="min-h-4 flex-1 text-[12px]">
            {error && (
              <p role="alert" className="text-[var(--color-ask)]">
                {error}
              </p>
            )}
          </div>
          <button
            type="submit"
            disabled={saving || !client}
            className="rounded bg-[var(--color-accent)] px-3 py-1.5 text-[13px] font-semibold text-[var(--color-on-signal)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] disabled:opacity-50"
          >
            {saving ? 'Saving…' : 'Save'}
          </button>
        </div>
      </form>

      {decisions.length === 0 ? (
        <p className="py-4 text-center text-[12px] text-[var(--color-text-dim)]">No bot decisions yet.</p>
      ) : (
        <table className={TABLE}>
          <thead>
            <tr>
              {['Time', 'Symbol', 'Signal', 'Outcome', 'Entry', 'Stop', 'Take-profit'].map((h) => (
                <th key={h} className={TH}>
                  {h}
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {decisions.map((d) => (
              <tr key={d.id} className="border-t border-[var(--color-desk-border)]">
                <td className={TD}>{formatClock(Date.parse(d.createdAt))}</td>
                <td className={TD}>{d.symbol}</td>
                <td className={`${TD} ${d.direction === 'UP' ? 'text-[var(--color-bid)]' : 'text-[var(--color-ask)]'}`}>
                  {d.direction === 'UP' ? '▲' : '▼'} {d.timeframe}
                </td>
                <td className={TD} title={d.message ?? undefined}>
                  {d.status.toLowerCase()}
                  {d.reason && <span className="ml-1 text-[var(--color-text-dim)]">· {BOT_REASON_TEXT[d.reason]}</span>}
                </td>
                <td className={TD}>{d.entryPrice ? formatPrice(d.entryPrice) : '—'}</td>
                <td className={TD}>{d.stopPrice ? formatPrice(d.stopPrice) : '—'}</td>
                <td className={TD}>{d.takeProfitPrice ? formatPrice(d.takeProfitPrice) : '—'}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}

      <BotBacktest
        client={client}
        reasonText={BOT_REASON_TEXT}
        settings={{
          timeframe: draft.timeframe,
          marginUsdt: draft.marginUsdt,
          leverage: Number(draft.leverage),
          maxPositions: Number(draft.maxPositions),
          stopLossPct: draft.stopLossPct,
          takeProfitPct: draft.takeProfitPct,
        }}
      />

      {trades && trades.trades.length > 0 && (
        <table className={TABLE}>
          <thead>
            <tr>
              {['Closed', 'Symbol', 'Side', 'Exit', 'Entry', 'Exit price', 'Net PnL'].map((h) => (
                <th key={h} className={TH}>
                  {h}
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {trades.trades.map((t) => (
              <tr key={`${t.symbol}-${t.closedAt}`} className="border-t border-[var(--color-desk-border)]">
                <td className={TD}>{formatClock(Date.parse(t.closedAt))}</td>
                <td className={TD}>
                  {t.symbol} <span className="text-[var(--color-text-dim)]">{t.leverage}×</span>
                </td>
                <td className={`${TD} ${t.direction === 'UP' ? 'text-[var(--color-bid)]' : 'text-[var(--color-ask)]'}`}>
                  {t.direction === 'UP' ? 'Long' : 'Short'} {t.timeframe}
                </td>
                <td className={TD}>{CLOSE_KIND_TEXT[t.closeKind]}</td>
                <td className={TD}>{formatPrice(t.entryPrice)}</td>
                <td className={TD}>{formatPrice(t.exitPrice)}</td>
                <td className={`${TD} ${signedClass(t.netPnl)}`}>{formatQuote(t.netPnl, true)} USDT</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </div>
  );
}
