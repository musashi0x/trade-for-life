'use client';

import { useCallback, useEffect, useState } from 'react';
import type {
  SignalBotConfig,
  SignalBotConfigRequest,
  SignalBotDecision,
  SignalBotDecisionReason,
} from '@trade-for-life/contracts';
import { ApiError } from '@/lib/api/marketData';
import type { PaperFuturesClient } from '@/lib/api/paperFuturesClient';
import { describePaperError } from '@/lib/paper/errors';
import { formatPrice } from '@/lib/paper/decimal';
import { formatClock } from '@/lib/trade/display';
import { TradeField } from '@/components/trade/TradeField';
import { Select, type SelectOption } from '@/components/ui/Select';

const TIMEFRAME_OPTIONS: readonly SelectOption<SignalBotConfig['timeframe']>[] = [
  { value: '1h', label: '1h' },
  { value: '4h', label: '4h' },
  { value: '1d', label: '1d' },
];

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

  // null: the bot is switched off on the server (404); undefined: any other failure, kept as is.
  const load = useCallback(async () => {
    if (!client) return undefined;
    try {
      const [cfg, page] = await Promise.all([client.getBotConfig(), client.listBotDecisions({ limit: 50 })]);
      return { cfg, decisions: page.decisions };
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

  return { available, config, decisions, reload, setConfig };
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

/** Configuration form and decision log of the signal bot. */
export function BotPanel({
  client,
  config,
  decisions,
  onSaved,
}: {
  client: PaperFuturesClient | null;
  config: SignalBotConfig;
  decisions: readonly SignalBotDecision[];
  onSaved: (config: SignalBotConfig) => void;
}) {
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
    </div>
  );
}
