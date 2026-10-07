'use client';

import { useId, useMemo, useState } from 'react';
import { Popover } from 'radix-ui';
import type { SymbolInfo } from '@trade-for-life/contracts';
import { formatChange, formatPrice as formatNumberPrice } from '@/lib/ui/format';

/** Rows rendered at once; typing narrows the rest. */
const MAX_RESULTS = 120;
const SYMBOL_INPUT = /^[A-Z0-9]{2,20}$/;

/** Ranks a pair for a query: exact base, base prefix, symbol prefix, then substring. */
function rank(s: SymbolInfo, q: string): number {
  if (!q) return 0;
  if (s.baseAsset === q || s.symbol === q) return 0;
  if (s.baseAsset.startsWith(q)) return 1;
  if (s.symbol.startsWith(q)) return 2;
  if (s.symbol.includes(q)) return 3;
  return -1;
}

/**
 * Searchable pair picker over the eligible universe (a Radix Popover with a combobox inside).
 * Arrow keys move through the list, Enter opens the highlighted pair. When the universe could
 * not be loaded, Enter still opens a typed symbol so the picker never traps the user.
 */
export function SymbolPicker({
  symbol,
  baseAsset,
  quoteAsset,
  universe,
  universeStatus,
  onSelect,
}: {
  symbol: string;
  baseAsset: string;
  quoteAsset: string;
  universe: readonly SymbolInfo[];
  universeStatus: 'loading' | 'ready' | 'error';
  onSelect: (symbol: string) => void;
}) {
  const uid = useId();
  const [open, setOpen] = useState(false);
  const [query, setQuery] = useState('');
  const [active, setActive] = useState(0);

  const q = query.trim().toUpperCase();
  const matches = useMemo(() => {
    if (!q) return universe.slice(0, MAX_RESULTS);
    const scored: { s: SymbolInfo; r: number; i: number }[] = [];
    universe.forEach((s, i) => {
      const r = rank(s, q);
      if (r >= 0) scored.push({ s, r, i });
    });
    // Rank first, then the universe's own order (highest volume first).
    scored.sort((a, b) => a.r - b.r || a.i - b.i);
    return scored.slice(0, MAX_RESULTS).map((x) => x.s);
  }, [universe, q]);

  const choose = (next: string) => {
    setOpen(false);
    setQuery('');
    setActive(0);
    if (next !== symbol) onSelect(next);
  };

  const onKeyDown = (e: React.KeyboardEvent<HTMLInputElement>) => {
    if (e.key === 'ArrowDown') {
      e.preventDefault();
      setActive((i) => Math.min(i + 1, Math.max(0, matches.length - 1)));
    } else if (e.key === 'ArrowUp') {
      e.preventDefault();
      setActive((i) => Math.max(0, i - 1));
    } else if (e.key === 'Enter') {
      e.preventDefault();
      const pick = matches[active]?.symbol ?? (SYMBOL_INPUT.test(q) ? q : null);
      if (pick) choose(pick);
    }
  };

  const listId = `${uid}-list`;
  const optionId = (i: number) => `${uid}-opt-${i}`;

  return (
    <Popover.Root
      open={open}
      onOpenChange={(next) => {
        setOpen(next);
        if (!next) setQuery('');
      }}
    >
      <Popover.Trigger asChild>
        <button
          type="button"
          aria-label={`Trading pair ${baseAsset}/${quoteAsset}. Change pair`}
          className="group inline-flex items-center gap-1.5 rounded px-1.5 py-1 hover:bg-[var(--color-desk-field)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)]"
        >
          <span className="text-[17px] font-semibold tracking-[-0.01em] text-[var(--color-text-primary)]">
            {baseAsset}
            <span className="text-[var(--color-text-dim)]">/{quoteAsset}</span>
          </span>
          <svg
            aria-hidden="true"
            viewBox="0 0 12 12"
            className="h-3 w-3 text-[var(--color-text-dim)] transition-transform group-data-[state=open]:rotate-180"
          >
            <path d="M2.5 4.5 6 8l3.5-3.5" fill="none" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" strokeLinejoin="round" />
          </svg>
        </button>
      </Popover.Trigger>
      <Popover.Portal>
        <Popover.Content
          align="start"
          sideOffset={6}
          collisionPadding={12}
          className="z-50 flex max-h-[min(28rem,var(--radix-popover-content-available-height))] w-[min(22rem,calc(100vw-1.5rem))] flex-col overflow-hidden rounded-md border border-[var(--color-desk-border)] bg-[var(--color-desk-panel)] shadow-[0_12px_32px_var(--color-modal-shadow)]"
        >
          <div className="border-b border-[var(--color-desk-border)] p-2">
            <input
              autoFocus
              role="combobox"
              aria-expanded="true"
              aria-controls={listId}
              aria-activedescendant={matches[active] ? optionId(active) : undefined}
              aria-label="Search pairs"
              placeholder="Search pairs, for example SOL"
              value={query}
              onChange={(e) => {
                setQuery(e.target.value);
                setActive(0);
              }}
              onKeyDown={onKeyDown}
              autoCapitalize="characters"
              autoComplete="off"
              spellCheck={false}
              className="w-full rounded border border-[var(--color-desk-border)] bg-[var(--color-desk-field)] px-2.5 py-1.5 text-[13px] text-[var(--color-text-primary)] placeholder:text-[var(--color-text-faint)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)]"
            />
          </div>
          <ul id={listId} role="listbox" aria-label="Pairs" className="min-h-0 flex-1 overflow-y-auto py-1">
            {matches.map((s, i) => (
              <li
                key={s.symbol}
                id={optionId(i)}
                role="option"
                aria-selected={i === active}
                onMouseEnter={() => setActive(i)}
                onMouseDown={(e) => e.preventDefault()}
                onClick={() => choose(s.symbol)}
                className={`grid cursor-pointer grid-cols-[1fr_auto_4.5rem] items-baseline gap-3 px-3 py-1 text-[12px] tabular-nums ${
                  i === active ? 'bg-[var(--color-row-hover)]' : ''
                }`}
              >
                <span className="text-[var(--color-text-primary)]">
                  {s.baseAsset}
                  <span className="text-[var(--color-text-dim)]">/{s.quoteAsset}</span>
                  {s.symbol === symbol && <span className="sr-only"> (current)</span>}
                </span>
                <span className="text-right text-[var(--color-text-secondary)]">
                  {formatNumberPrice(s.lastPrice)}
                </span>
                <span
                  className={`text-right ${s.priceChangePercent24h >= 0 ? 'text-[var(--color-bid)]' : 'text-[var(--color-ask)]'}`}
                >
                  {formatChange(s.priceChangePercent24h)}
                </span>
              </li>
            ))}
            {matches.length === 0 && (
              <li className="px-3 py-3 text-[12px] text-[var(--color-text-dim)]">
                {universeStatus === 'loading'
                  ? 'Loading pairs…'
                  : SYMBOL_INPUT.test(q)
                    ? `No listed pair matches. Press Enter to open ${q} anyway.`
                    : universeStatus === 'error'
                      ? 'Pairs could not be loaded. Type a symbol such as ETHUSDT and press Enter.'
                      : 'No pair matches that search.'}
              </li>
            )}
          </ul>
        </Popover.Content>
      </Popover.Portal>
    </Popover.Root>
  );
}
