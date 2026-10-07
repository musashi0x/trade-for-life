import type { ReactNode } from 'react';

/** A bordered message block for the states a feed tab can be in besides showing rows. */
export function Notice({ title, children }: { title: string; children: ReactNode }) {
  return (
    <div className="max-w-xl rounded-md border border-[var(--color-border-subtle)] px-5 py-6">
      <h2 className="text-base font-semibold text-[var(--color-text-primary)]">{title}</h2>
      <p className="mt-2 text-sm leading-relaxed text-[var(--color-text-muted)]">{children}</p>
    </div>
  );
}
