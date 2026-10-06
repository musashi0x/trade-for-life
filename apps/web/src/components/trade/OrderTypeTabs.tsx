'use client';

/** The order-type tabs a form can show. These are UI tabs, not the API's order types. */
export type OrderTab = 'LIMIT' | 'MARKET' | 'STOP_LIMIT' | 'OCO';

const TABS: readonly { value: OrderTab; label: string }[] = [
  { value: 'LIMIT', label: 'Limit' },
  { value: 'MARKET', label: 'Market' },
  { value: 'STOP_LIMIT', label: 'Stop-limit' },
  { value: 'OCO', label: 'OCO' },
];

/**
 * The order-type tabs. A tab listed in `unavailable` is shown disabled with its reason, for
 * example OCO on a pair whose exchange rules do not allow it.
 */
export function OrderTypeTabs({
  value,
  onChange,
  unavailable = {},
}: {
  value: OrderTab;
  onChange: (tab: OrderTab) => void;
  unavailable?: Partial<Record<OrderTab, string>>;
}) {
  return (
    <div role="tablist" aria-label="Order type" className="flex items-center gap-4">
      {TABS.map((t) => {
        const active = t.value === value;
        const reason = unavailable[t.value];
        return (
          <button
            key={t.value}
            type="button"
            role="tab"
            aria-selected={active}
            disabled={reason !== undefined}
            title={reason}
            aria-label={reason ? `${t.label} (${reason.toLowerCase()})` : undefined}
            onClick={() => onChange(t.value)}
            className={`relative py-2 text-[13px] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] disabled:cursor-not-allowed disabled:text-[var(--color-text-faint)] ${
              active
                ? 'font-semibold text-[var(--color-text-primary)] after:absolute after:inset-x-0 after:-bottom-px after:h-0.5 after:bg-[var(--color-warn)]'
                : 'text-[var(--color-text-dim)] hover:text-[var(--color-text-primary)]'
            }`}
          >
            {t.label}
          </button>
        );
      })}
    </div>
  );
}
