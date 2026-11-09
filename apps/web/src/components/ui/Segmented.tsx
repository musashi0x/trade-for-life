'use client';

/**
 * A row of mutually exclusive choices (a radio group drawn as buttons), for short option sets
 * where every choice should stay visible. Generic over the value union like `Select`.
 */
export function Segmented<T extends string>({
  label,
  value,
  options,
  onChange,
  disabled,
  stretch,
}: {
  /** Accessible name of the group. */
  label: string;
  value: T;
  options: readonly { value: T; label: string }[];
  onChange: (value: T) => void;
  disabled?: boolean;
  /** Fill the row, every choice the same width. */
  stretch?: boolean;
}) {
  return (
    <div
      role="radiogroup"
      aria-label={label}
      className={`gap-0.5 rounded bg-[var(--color-desk-field)] p-0.5 ${stretch ? 'grid auto-cols-fr grid-flow-col' : 'inline-flex'}`}
    >
      {options.map((o) => {
        const active = o.value === value;
        return (
          <button
            key={o.value}
            type="button"
            role="radio"
            aria-checked={active}
            disabled={disabled}
            onClick={() => onChange(o.value)}
            className={`whitespace-nowrap rounded px-2.5 py-1 text-[12px] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] disabled:opacity-50 ${
              active
                ? 'bg-[var(--color-desk-panel)] font-semibold text-[var(--color-text-primary)] shadow-sm'
                : 'text-[var(--color-text-dim)] hover:text-[var(--color-text-primary)]'
            }`}
          >
            {o.label}
          </button>
        );
      })}
    </div>
  );
}
