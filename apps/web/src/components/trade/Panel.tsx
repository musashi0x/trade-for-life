/**
 * Panel chrome shared by the workspace's book, tape, chart and order panels: a thin header row
 * with the panel's name on the left and its status or controls on the right.
 */
export function PanelHeader({
  title,
  children,
}: {
  title: React.ReactNode;
  children?: React.ReactNode;
}) {
  return (
    <div className="flex h-9 shrink-0 items-center gap-3 border-b border-[var(--color-desk-border)] px-3">
      <h2 className="text-[13px] font-semibold text-[var(--color-text-primary)]">{title}</h2>
      {children && <div className="ml-auto flex min-w-0 items-center gap-2">{children}</div>}
    </div>
  );
}

/** Classes for a workspace panel surface. */
export const PANEL = 'min-w-0 bg-[var(--color-desk-panel)]';
