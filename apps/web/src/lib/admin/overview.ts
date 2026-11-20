import type { AdminUserFilter } from '@trade-for-life/contracts';
import { formatQuote } from '@/lib/paper/decimal';

/** The overview's filter chips, in order, with each one's empty-list message. */
export const USER_FILTERS: readonly {
  value: AdminUserFilter | 'all';
  label: string;
  empty: string;
}[] = [
  { value: 'all', label: 'All', empty: 'No users match.' },
  { value: 'bot_on', label: 'Bot on', empty: 'No user has a bot on.' },
  { value: 'bot_open', label: 'Open bot positions', empty: 'No user has an open bot position.' },
  { value: 'telegram', label: 'Telegram', empty: 'No user has Telegram linked.' },
  { value: 'banned', label: 'Banned', empty: 'No user is banned.' },
];

/** `?filter=` as a filter, or null for anything the API does not know. */
export function parseFilter(raw: string | null): AdminUserFilter | null {
  return USER_FILTERS.some((f) => f.value === raw && raw !== 'all')
    ? (raw as AdminUserFilter)
    : null;
}

/** `?page=` as a 1-based page number. */
export function parsePage(raw: string | null): number {
  const n = Number(raw);
  return Number.isInteger(n) && n >= 1 ? n : 1;
}

/** Postgres filters page by first activity and cannot be combined with search. */
export function isPostgresFilter(filter: AdminUserFilter | null): boolean {
  return filter !== null && filter !== 'banned';
}

/** Label the list as filtered only when the API echoed the filter; an older API ignores it. */
export function filterApplied(
  requested: AdminUserFilter | null,
  echoed: AdminUserFilter | null | undefined,
): boolean {
  return requested !== null && echoed === requested;
}

export function emptyMessage(filter: AdminUserFilter | null, query: string): string {
  if (query) return `No users match "${query}".`;
  return USER_FILTERS.find((f) => f.value === (filter ?? 'all'))?.empty ?? 'No users match.';
}

/** A count, or "—" when the API could not get it. */
export function countText(n: number | null | undefined): string {
  return n == null ? '—' : n.toLocaleString('en-US');
}

/** Bot net PnL with its sign, so colour is never the only cue; "—" with no trades. */
export function pnlText(pnl: string | null | undefined): string {
  return pnl == null ? '—' : `${formatQuote(pnl, true)} USDT`;
}
