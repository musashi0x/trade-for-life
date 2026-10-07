'use client';

/**
 * A Binance-style order input: the label inside the box on the left, the value right-aligned,
 * the unit on the right. The whole box is the label, so clicking anywhere focuses the input.
 */
export function TradeField({
  label,
  unit,
  value,
  onChange,
  onBlur,
  disabled,
  readOnly,
  placeholder,
  invalid,
  describedBy,
}: {
  label: string;
  unit: string;
  value: string;
  onChange?: (value: string) => void;
  onBlur?: () => void;
  disabled?: boolean;
  readOnly?: boolean;
  placeholder?: string;
  invalid?: boolean;
  describedBy?: string;
}) {
  return (
    <label
      className={`flex h-9 items-center gap-2 rounded border bg-[var(--color-desk-field)] px-2.5 focus-within:border-[var(--color-border-focus)] ${
        invalid ? 'border-[var(--color-ask)]' : 'border-transparent hover:border-[var(--color-desk-border)]'
      } ${disabled ? 'opacity-60' : ''}`}
    >
      <span className="shrink-0 text-[12px] text-[var(--color-text-dim)]">{label}</span>
      <input
        value={value}
        onChange={onChange ? (e) => onChange(e.target.value) : undefined}
        onBlur={onBlur}
        disabled={disabled}
        readOnly={readOnly}
        placeholder={placeholder}
        inputMode="decimal"
        autoComplete="off"
        spellCheck={false}
        aria-label={`${label} (${unit})`}
        aria-invalid={invalid || undefined}
        aria-describedby={describedBy}
        className="min-w-0 flex-1 bg-transparent text-right text-[13px] tabular-nums text-[var(--color-text-primary)] outline-none placeholder:text-[var(--color-text-faint)] disabled:cursor-not-allowed"
      />
      <span className="shrink-0 text-[12px] text-[var(--color-text-muted)]">{unit}</span>
    </label>
  );
}
