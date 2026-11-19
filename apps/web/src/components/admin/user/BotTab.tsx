'use client';

import { useState } from 'react';
import { Dialog } from 'radix-ui';
import type { PaperFuturesAccount, PaperFuturesOrder } from '@trade-for-life/contracts';
import { Section } from '@/components/admin/AdminShell';
import { BotDecisionLog } from '@/components/futures/BotDecisionLog';
import { BotSettingsForm } from '@/components/futures/BotSettingsForm';
import { BotSummary } from '@/components/futures/BotSummary';
import { BotPositionsTable, BotTradesTable } from '@/components/futures/BotTables';
import { DIALOG_OVERLAY, SECONDARY_BUTTON } from '@/components/trade/ResetAccountDialog';
import { useSignalBot } from '@/hooks/useSignalBot';
import { botPositions, openPnl, toBotDraft, type BotDraft } from '@/lib/futures/bot';
import { Off, Placeholder, type UserClients } from './parts';

const SETTINGS_DIALOG =
  'fixed left-1/2 top-[6vh] z-50 max-h-[88vh] w-[min(30rem,calc(100vw-2rem))] -translate-x-1/2 overflow-y-auto rounded-md border border-[var(--color-desk-border)] bg-[var(--color-desk-panel)] p-5 shadow-[0_16px_48px_var(--color-modal-shadow)] focus:outline-none';

/**
 * What the user sees on their own bot page, built from the same parts: summary, open bot
 * positions, the decision log with its filter and paging, and closed trades. No backtest: the
 * admin API does not mount it.
 */
export function BotTab({
  clients,
  account,
  openOrders,
  onSaved,
}: {
  clients: UserClients;
  account: PaperFuturesAccount | null | undefined;
  openOrders: readonly PaperFuturesOrder[];
  onSaved: (message: string) => void;
}) {
  const bot = useSignalBot(clients.futures);

  if (bot.state === 'disabled') return <Off>The signal bot is off on this server.</Off>;
  if (bot.state === 'failed') return <Off>The bot did not answer. Reload the page.</Off>;
  if (!bot.config) return <Placeholder />;

  const held = botPositions(account?.positions ?? [], openOrders);
  return (
    <div className="flex flex-col gap-4">
      <Section
        title="Performance"
        actions={
          <SettingsDialog
            clients={clients}
            bot={bot}
            onSaved={() => {
              void bot.reload();
              onSaved('Bot settings saved.');
            }}
          />
        }
      >
        <BotSummary open={openPnl(held.map((b) => b.position))} trades={bot.trades} />
      </Section>
      <Section title={`Open bot positions (${held.length})`}>
        <BotPositionsTable positions={held} />
      </Section>
      <Section title="Decision log">
        <BotDecisionLog bot={bot} />
      </Section>
      <Section title={`Closed trades${bot.trades ? ` (${bot.trades.summary.trades})` : ''}`}>
        <BotTradesTable trades={bot.trades?.trades ?? []} />
      </Section>
    </div>
  );
}

function SettingsDialog({
  clients,
  bot,
  onSaved,
}: {
  clients: UserClients;
  bot: ReturnType<typeof useSignalBot>;
  onSaved: () => void;
}) {
  const [open, setOpen] = useState(false);
  const [draft, setDraft] = useState<BotDraft | null>(null);
  const config = bot.config;
  if (!config) return null;

  return (
    <Dialog.Root
      open={open}
      onOpenChange={(next) => {
        // A fresh draft from the saved config each time, so a cancelled edit leaves nothing behind.
        if (next) setDraft(toBotDraft(config));
        setOpen(next);
      }}
    >
      <Dialog.Trigger asChild>
        <button type="button" className={SECONDARY_BUTTON}>
          Edit settings
        </button>
      </Dialog.Trigger>
      <Dialog.Portal>
        <Dialog.Overlay className={DIALOG_OVERLAY} />
        <Dialog.Content className={SETTINGS_DIALOG} aria-describedby={undefined}>
          <div className="mb-3 flex items-center justify-between gap-2">
            <Dialog.Title className="text-[15px] font-semibold text-[var(--color-text-primary)]">
              Bot settings
            </Dialog.Title>
            <Dialog.Close asChild>
              <button type="button" className={SECONDARY_BUTTON}>
                Close
              </button>
            </Dialog.Close>
          </div>
          {draft && (
            <BotSettingsForm
              client={clients.futures}
              config={config}
              draft={draft}
              onDraft={setDraft}
              onSaved={(next) => {
                bot.setConfig(next);
                setOpen(false);
                onSaved();
              }}
            />
          )}
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  );
}
