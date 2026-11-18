'use client';

import { useState, type ReactNode } from 'react';
import type { SignalBotConfig } from '@trade-for-life/contracts';
import type { PaperFuturesClient } from '@/lib/api/paperFuturesClient';
import { describePaperError } from '@/lib/paper/errors';
import { formatQuote } from '@/lib/paper/decimal';
import {
  BOT_BOLLINGER,
  BOT_DIRECTIONS,
  BOT_OPPOSITES,
  BOT_SCOPES,
  BOT_TIMEFRAMES,
  BOT_TRAILING,
  botRisk,
  toBotDraft,
  toBotRequest,
  type BotDraft,
  type BotOption,
} from '@/lib/futures/bot';
import { TradeField } from '@/components/trade/TradeField';
import { FormMessages, FormNote, SummaryRow } from '@/components/trade/formParts';
import { Segmented } from '@/components/ui/Segmented';

function Section({ title, children }: { title: string; children: ReactNode }) {
  return (
    <fieldset className="flex flex-col gap-2.5">
      <legend className="mb-2 text-[11px] font-semibold uppercase tracking-wide text-[var(--color-text-dim)]">
        {title}
      </legend>
      {children}
    </fieldset>
  );
}

/** A labelled option picker with the chosen option's explanation under it. */
function OptionField<T extends string>({
  label,
  options,
  value,
  onChange,
}: {
  label: string;
  options: readonly BotOption<T>[];
  value: T;
  onChange: (value: T) => void;
}) {
  return (
    <div className="flex flex-col gap-1">
      <span className="text-[12px] text-[var(--color-text-secondary)]">{label}</span>
      <Segmented label={label} value={value} options={options} onChange={onChange} stretch />
      <FormNote>{options.find((o) => o.value === value)?.hint}</FormNote>
    </div>
  );
}

const money = (v: string | null) => (v === null ? '—' : `${formatQuote(v)} USDT`);

/**
 * Every bot setting, grouped, with a live risk preview. The draft lives in the parent so the
 * backtest can replay unsaved settings.
 */
export function BotSettingsForm({
  client,
  config,
  draft,
  onDraft,
  onSaved,
}: {
  client: PaperFuturesClient | null;
  config: SignalBotConfig;
  draft: BotDraft;
  onDraft: (draft: BotDraft) => void;
  onSaved: (config: SignalBotConfig) => void;
}) {
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const saved = toBotDraft(config);
  const dirty = JSON.stringify(saved) !== JSON.stringify(draft);
  const risk = botRisk(draft);
  const set = (patch: Partial<BotDraft>) => {
    onDraft({ ...draft, ...patch });
    setError(null);
    setNotice(null);
  };

  async function save(event: React.FormEvent) {
    event.preventDefault();
    if (!client) return;
    setSaving(true);
    setError(null);
    try {
      const next = await client.putBotConfig(toBotRequest(draft));
      onSaved(next);
      onDraft(toBotDraft(next));
      setNotice(
        next.enabled
          ? 'Saved. The bot trades the next signal with these settings.'
          : 'Saved. The bot is off.',
      );
    } catch (err) {
      setError(describePaperError(err));
    } finally {
      setSaving(false);
    }
  }

  return (
    <form onSubmit={save} noValidate className="flex flex-col gap-5 p-3">
      <button
        type="button"
        role="switch"
        aria-checked={draft.enabled}
        onClick={() => set({ enabled: !draft.enabled })}
        className="flex items-center justify-between gap-3 rounded bg-[var(--color-desk-field)] px-3 py-2.5 text-left focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)]"
      >
        <span>
          <span className="block text-[13px] font-semibold text-[var(--color-text-primary)]">
            {draft.enabled ? 'Bot is on' : 'Bot is off'}
          </span>
          <span className="block text-[11px] text-[var(--color-text-dim)]">
            {draft.enabled
              ? 'Trades new confirmed crossovers.'
              : 'Open bot positions keep their exits.'}
          </span>
        </span>
        <span
          aria-hidden
          className={`relative h-5 w-9 shrink-0 rounded-full transition-colors ${
            draft.enabled ? 'bg-[var(--color-bid)]' : 'bg-[var(--color-desk-border)]'
          }`}
        >
          <span
            className={`absolute top-0.5 h-4 w-4 rounded-full bg-white transition-transform ${
              draft.enabled ? 'translate-x-[18px]' : 'translate-x-0.5'
            }`}
          />
        </span>
      </button>

      <Section title="Signals">
        <OptionField
          label="Timeframe"
          options={BOT_TIMEFRAMES}
          value={draft.timeframe}
          onChange={(timeframe) => set({ timeframe })}
        />
        <OptionField
          label="Symbols"
          options={BOT_SCOPES}
          value={draft.symbolScope}
          onChange={(symbolScope) => set({ symbolScope })}
        />
        <OptionField
          label="Direction"
          options={BOT_DIRECTIONS}
          value={draft.direction}
          onChange={(direction) => set({ direction })}
        />
        <OptionField
          label="On an opposite signal"
          options={BOT_OPPOSITES}
          value={draft.onOpposite}
          onChange={(onOpposite) => set({ onOpposite })}
        />
      </Section>

      <Section title="Entry filters">
        <FormNote>
          A crossover already confirms only when the next candle closes beyond EMA7. These add to
          that.
        </FormNote>
        <OptionField
          label="Bollinger Bands"
          options={BOT_BOLLINGER}
          value={draft.entryBollinger ? 'ON' : 'OFF'}
          onChange={(v) => set({ entryBollinger: v === 'ON' })}
        />
        <TradeField
          label="Minimum volume"
          unit="× avg"
          value={draft.minVolumeRatio}
          onChange={(v) => set({ minVolumeRatio: v })}
        />
        <FormNote>
          The confirm candle&apos;s volume must beat this multiple of the 20-candle average, for
          example 1.2. 0 turns it off; otherwise 1–10.
        </FormNote>
      </Section>

      <Section title="Position size">
        <TradeField
          label="Margin per position"
          unit="USDT"
          value={draft.marginUsdt}
          onChange={(v) => set({ marginUsdt: v })}
        />
        <div className="grid grid-cols-2 gap-2">
          <TradeField
            label="Leverage"
            unit="×"
            value={draft.leverage}
            onChange={(v) => set({ leverage: v })}
          />
          <TradeField
            label="Max open"
            unit="pos."
            value={draft.maxPositions}
            onChange={(v) => set({ maxPositions: v })}
          />
        </div>
        <FormNote>Margin 10–100,000 USDT, leverage 1–20×, up to 20 open positions.</FormNote>
      </Section>

      <Section title="Exits">
        <div className="grid grid-cols-2 gap-2">
          <TradeField
            label="Stop-loss"
            unit="%"
            value={draft.stopLossPct}
            onChange={(v) => set({ stopLossPct: v })}
            invalid={risk.stopInsideLiquidation === false}
          />
          <TradeField
            label="Take-profit"
            unit="%"
            value={draft.takeProfitPct}
            onChange={(v) => set({ takeProfitPct: v })}
          />
        </div>
        {risk.stopInsideLiquidation === false && (
          <FormNote tone="bad">
            At {draft.leverage}× a {risk.liquidationPct}% move liquidates first, so the stop-loss
            must be below it.
          </FormNote>
        )}
        <OptionField
          label="Stop-loss mode"
          options={BOT_TRAILING}
          value={draft.trailingStop}
          onChange={(trailingStop) => set({ trailingStop })}
        />
        <FormNote>
          Both close the whole position at the mark price, from the average entry. Stops are checked
          on 1-second samples, so a fast wick can pass one.
        </FormNote>
      </Section>

      <Section title="Risk per position (estimate)">
        <div className="flex flex-col gap-1.5 rounded border border-[var(--color-desk-border)] px-3 py-2.5">
          <SummaryRow label="Position size" value={money(risk.notional)} />
          <SummaryRow
            label="Loss at stop-loss"
            value={risk.lossAtStop ? `−${formatQuote(risk.lossAtStop)} USDT` : '—'}
            tone="bad"
          />
          <SummaryRow
            label="Profit at take-profit"
            value={risk.profitAtTarget ? `+${formatQuote(risk.profitAtTarget)} USDT` : '—'}
          />
          <SummaryRow
            label="Reward : risk"
            value={risk.rewardRisk ? `${risk.rewardRisk} : 1` : '—'}
          />
          <SummaryRow
            label="Liquidation after"
            value={risk.liquidationPct ? `${risk.liquidationPct}% move` : '—'}
            tone={risk.stopInsideLiquidation === false ? 'bad' : 'normal'}
          />
          <SummaryRow label="Margin if all positions open" value={money(risk.maxMargin)} />
        </div>
        <FormNote>
          Before fees, slippage and funding. Liquidation uses the most conservative bracket; most
          symbols allow more.
        </FormNote>
      </Section>

      <div className="flex flex-col gap-2">
        <FormMessages error={error} notice={notice} />
        <div className="flex items-center gap-2">
          <button
            type="button"
            onClick={() => set(saved)}
            disabled={!dirty || saving}
            className="rounded px-3 py-1.5 text-[13px] text-[var(--color-text-secondary)] hover:text-[var(--color-text-primary)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] disabled:opacity-40"
          >
            Discard changes
          </button>
          <button
            type="submit"
            disabled={saving || !client || !dirty}
            className="ml-auto rounded bg-[var(--color-accent)] px-4 py-1.5 text-[13px] font-semibold text-[var(--color-on-signal)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] disabled:opacity-50"
          >
            {saving ? 'Saving…' : dirty ? 'Save settings' : 'Saved'}
          </button>
        </div>
      </div>
    </form>
  );
}
