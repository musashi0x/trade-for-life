import Link from 'next/link';
import { SIMULATED_BADGE, SIMULATED_DOT } from './ResetAccountDialog';

type Mode = 'spot' | 'futures';

const SEGMENT =
  'inline-flex h-full min-w-[4.25rem] items-center justify-center rounded-[5px] px-3 text-[12px] font-medium focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)]';
const ACTIVE = `${SEGMENT} bg-[var(--color-surface-hover)] text-[var(--color-text-primary)]`;
const IDLE = `${SEGMENT} text-[var(--color-text-muted)] transition-colors hover:text-[var(--color-text-primary)]`;
const DISABLED = `${SEGMENT} cursor-not-allowed text-[var(--color-text-muted)] opacity-50`;

/**
 * The simulated badge, the Spot | Futures switch and a fixed-width action slot. Both paper pages
 * render it as the header's whole right-hand group; the slot keeps its width when a page has no
 * action, so the badge does not move when switching between them.
 */
export function MarketModeSwitch({
  mode,
  symbol,
  futuresAvailable = true,
  action,
}: {
  mode: Mode;
  symbol: string;
  futuresAvailable?: boolean;
  action?: React.ReactNode;
}) {
  const q = `?symbol=${encodeURIComponent(symbol)}`;
  const segment = (target: Mode, label: string, href: string, enabled: boolean) => {
    if (target === mode) {
      return (
        <span aria-current="page" className={ACTIVE}>
          {label}
        </span>
      );
    }
    if (!enabled) {
      return (
        <span aria-disabled="true" title="Paper futures is not enabled" className={DISABLED}>
          {label}
        </span>
      );
    }
    return (
      <Link href={href} className={IDLE}>
        {label}
      </Link>
    );
  };

  return (
    <>
      <span data-testid="simulated-label" className={SIMULATED_BADGE}>
        <span aria-hidden className={SIMULATED_DOT} />
        Simulated
      </span>
      <nav
        aria-label="Market"
        className="inline-flex h-7 items-center gap-0.5 rounded-md border border-[var(--color-border-strong)] p-0.5"
      >
        {segment('spot', 'Spot', `/paper${q}`, true)}
        {segment('futures', 'Futures', `/paper/futures${q}`, futuresAvailable)}
      </nav>
      <span className="inline-flex min-w-[5rem] justify-end">{action}</span>
    </>
  );
}
