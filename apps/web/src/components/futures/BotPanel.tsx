'use client';

import Link from 'next/link';
import type {
  PaperFuturesAccount,
  PaperFuturesOrder,
  SignalBotConfig,
  SignalBotDecision,
  SignalBotTradesResponse,
} from '@trade-for-life/contracts';
import { BOT_DIRECTIONS, BOT_OPPOSITES, BOT_SCOPES, botPositions, openPnl } from '@/lib/futures/bot';
import { BotSummary } from './BotSummary';
import { BotDecisionsTable } from './BotTables';

/** How many decisions the dock shows; the bot page has the full log. */
const RECENT = 10;

const label = <T extends string>(options: readonly { value: T; label: string }[], value: T) =>
  options.find((o) => o.value === value)?.label ?? value;

/** The futures dock's Bot tab: a summary of the bot and its latest decisions, linking to the bot page. */
export function BotPanel({
  account,
  openOrders,
  config,
  decisions,
  trades,
}: {
  account: PaperFuturesAccount | null;
  openOrders: readonly PaperFuturesOrder[];
  config: SignalBotConfig;
  decisions: readonly SignalBotDecision[];
  trades: SignalBotTradesResponse | null;
}) {
  const open = openPnl(botPositions(account?.positions ?? [], openOrders).map((b) => b.position));
  return (
    <div className="flex flex-col gap-4 p-3">
      {/* Sticky: the dock is short, so scrolling the decisions would otherwise hide the link. */}
      <div className="sticky top-0 z-10 -mt-3 flex flex-wrap items-center gap-x-3 gap-y-1 bg-[var(--color-desk-panel)] pb-1 pt-3 text-[12px] text-[var(--color-text-secondary)]">
        <span className={`font-semibold ${config.enabled ? 'text-[var(--color-bid)]' : 'text-[var(--color-text-dim)]'}`}>
          {config.enabled ? '● On' : '○ Off'}
        </span>
        <span>
          {config.timeframe} · {label(BOT_SCOPES, config.symbolScope)} · {label(BOT_DIRECTIONS, config.direction)} ·{' '}
          {config.marginUsdt} USDT × {config.leverage} · SL {config.stopLossPct}% / TP {config.takeProfitPct}% · opposite:{' '}
          {label(BOT_OPPOSITES, config.onOpposite).toLowerCase()}
        </span>
        <Link
          href="/paper/futures/bot"
          className="ml-auto shrink-0 whitespace-nowrap rounded bg-[var(--color-accent)] px-3 py-1.5 text-[13px] font-semibold text-[var(--color-on-signal)] hover:bg-[var(--color-accent-hover)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)]"
        >
          Settings & full history
        </Link>
      </div>
      <BotSummary open={open} trades={trades} />
      <BotDecisionsTable decisions={decisions.slice(0, RECENT)} />
    </div>
  );
}
