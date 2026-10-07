'use client';

import { Select as SelectPrimitive } from 'radix-ui';

export type SelectOption<T extends string> = {
  value: T;
  label: string;
  disabled?: boolean;
};

/**
 * Radix refuses an empty-string item value — it reserves `''` for "clear the selection", so
 * an `<Item value="">` throws. Several filters here legitimately have an "All / Both" choice
 * whose domain value is `''`, so it is swapped for this sentinel at the Radix boundary and
 * swapped back on the way out. Callers keep using `''`. When no option is `''`, the empty
 * value is passed through as Radix's own "nothing selected", which shows the placeholder.
 */
const EMPTY = '__empty__';

const fromRadix = (value: string) => (value === EMPTY ? '' : value);

function Chevron({ className }: { className?: string }) {
  return (
    <svg viewBox="0 0 12 12" width="10" height="10" aria-hidden className={className}>
      <path
        d="M2.5 4.5 6 8l3.5-3.5"
        fill="none"
        stroke="currentColor"
        strokeWidth="1.5"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
    </svg>
  );
}

const scrollButtonClass =
  'flex h-5 cursor-default items-center justify-center bg-[var(--color-surface-raised)] text-[var(--color-text-muted)]';

/**
 * Type scale and padding live here rather than in a caller's `className` because Tailwind
 * resolves conflicting utilities by stylesheet order, not by attribute order — a caller
 * passing `text-[10px]` alongside the base `text-sm` would win or lose unpredictably.
 * The three steps match the type scale already in use: `sm` is the dense list chrome, `md`
 * the settings forms, `lg` the roomier standalone tables.
 */
const sizeClass = {
  sm: {
    trigger: 'px-1.5 py-0.5 text-[10px] text-[var(--color-text-muted)]',
    content: 'text-[10px]',
    item: 'py-0.5 pl-5 pr-2',
    indicator: 'left-1',
  },
  md: {
    trigger: 'px-2 py-1 text-[12px] text-[var(--color-text-primary)]',
    content: 'text-[12px]',
    item: 'py-1 pl-5 pr-2',
    indicator: 'left-1',
  },
  lg: {
    trigger: 'px-2 py-1 text-sm text-[var(--color-text-primary)]',
    content: 'text-sm',
    item: 'py-1 pl-6 pr-2',
    indicator: 'left-1.5',
  },
} as const;

export type SelectSize = keyof typeof sizeClass;

/**
 * The app's single dropdown. It replaces the native `<select>` because a native option list is
 * painted by the OS and ignores the theme tokens entirely — on a dark board the popup was the
 * one white rectangle on screen.
 *
 * Generic over the value union so `onValueChange` hands back `Timeframe` or `SortKey` rather
 * than a bare `string`, which is what the call sites were casting away before.
 */
export function Select<T extends string>({
  value,
  options,
  onValueChange,
  label,
  placeholder,
  className,
  size = 'md',
  variant = 'box',
  disabled,
}: {
  value: T;
  options: readonly SelectOption<T>[];
  onValueChange: (value: T) => void;
  /** Accessible name. These controls sit in a toolbar with no visible `<label>`. */
  label: string;
  placeholder?: string;
  /** Applied to the trigger, for width only — type scale belongs to `size`. */
  className?: string;
  size?: SelectSize;
  /**
   * `box` is the bordered field. `bare` is just the value and chevron in the surrounding text's
   * font and colour, for a dropdown that sits in a row of tabs.
   */
  variant?: 'box' | 'bare';
  disabled?: boolean;
}) {
  const sz = sizeClass[size];
  const hasEmptyOption = options.some((o) => o.value === '');
  const toRadix = (v: string) => (v === '' && hasEmptyOption ? EMPTY : v);
  const triggerClass =
    variant === 'bare'
      ? [
          'flex items-center gap-1 bg-transparent outline-none',
          'focus-visible:ring-2 focus-visible:ring-[var(--color-accent)]',
          'disabled:cursor-not-allowed disabled:text-[var(--color-text-faint)]',
        ]
      : [
          'flex items-center justify-between gap-1.5 rounded border border-[var(--color-border-subtle)]',
          'bg-[var(--color-surface-raised)] hover:bg-[var(--color-surface-hover)]',
          'focus:outline-none focus-visible:border-[var(--color-border-focus)]',
          'disabled:cursor-not-allowed disabled:text-[var(--color-text-faint)]',
          sz.trigger,
        ];

  return (
    <SelectPrimitive.Root
      value={toRadix(value)}
      onValueChange={(next) => onValueChange(fromRadix(next) as T)}
      disabled={disabled}
    >
      <SelectPrimitive.Trigger
        aria-label={label}
        className={[...triggerClass, className ?? ''].join(' ')}
      >
        <SelectPrimitive.Value placeholder={placeholder} />
        <SelectPrimitive.Icon className={variant === 'bare' ? '' : 'text-[var(--color-text-muted)]'}>
          <Chevron />
        </SelectPrimitive.Icon>
      </SelectPrimitive.Trigger>

      <SelectPrimitive.Portal>
        <SelectPrimitive.Content
          // `popper` (not the default `item-aligned`) so the list opens below the trigger and
          // can be pinned to its width; item-aligned overlays the control and reads as a jump.
          position="popper"
          sideOffset={4}
          className={[
            'z-50 overflow-hidden rounded border border-[var(--color-border-strong)]',
            'bg-[var(--color-surface-raised)] shadow-[0_8px_24px_var(--color-modal-shadow)]',
            'min-w-[var(--radix-select-trigger-width)]',
            'max-h-[var(--radix-select-content-available-height)]',
            sz.content,
          ].join(' ')}
        >
          <SelectPrimitive.ScrollUpButton className={scrollButtonClass}>
            <Chevron className="rotate-180" />
          </SelectPrimitive.ScrollUpButton>

          <SelectPrimitive.Viewport className="p-1">
            {options.map((option) => (
              <SelectPrimitive.Item
                key={option.value}
                value={toRadix(option.value)}
                disabled={option.disabled}
                className={[
                  'relative flex cursor-default select-none items-center rounded',
                  'text-[var(--color-text-secondary)] outline-none',
                  'data-[highlighted]:bg-[var(--color-row-hover)] data-[highlighted]:text-[var(--color-text-primary)]',
                  'data-[state=checked]:text-[var(--color-text-primary)]',
                  'data-[disabled]:text-[var(--color-text-faint)]',
                  sz.item,
                ].join(' ')}
              >
                <SelectPrimitive.ItemIndicator
                  className={`absolute text-[var(--color-accent)] ${sz.indicator}`}
                >
                  ✓
                </SelectPrimitive.ItemIndicator>
                <SelectPrimitive.ItemText>{option.label}</SelectPrimitive.ItemText>
              </SelectPrimitive.Item>
            ))}
          </SelectPrimitive.Viewport>

          <SelectPrimitive.ScrollDownButton className={scrollButtonClass}>
            <Chevron />
          </SelectPrimitive.ScrollDownButton>
        </SelectPrimitive.Content>
      </SelectPrimitive.Portal>
    </SelectPrimitive.Root>
  );
}
