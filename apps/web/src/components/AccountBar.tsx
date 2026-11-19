'use client';

// `Show` replaced the v6 `SignedIn`/`SignedOut` components in @clerk/nextjs v7.
import Link from 'next/link';
import { Show, SignInButton, UserButton } from '@clerk/nextjs';
import { DropdownMenu } from 'radix-ui';
import { useTheme } from '@/hooks/useTheme';
import { useIsAdmin } from '@/hooks/useAdminClient';
import { THEME_CYCLE, themeLabel, type ThemePreference } from '@/lib/theme';

const itemClass =
  'flex cursor-default select-none items-center justify-between gap-4 rounded px-2 py-1.5 text-[12px] text-[var(--color-text-secondary)] outline-none data-[highlighted]:bg-[var(--color-row-hover)] data-[highlighted]:text-[var(--color-text-primary)]';
const separatorClass = 'my-1 h-px bg-[var(--color-border-subtle)]';
const labelClass = 'px-2 py-1 text-[10px] uppercase tracking-[0.06em] text-[var(--color-text-faint)]';

/**
 * The right side of the header: one menu for settings, theme and navigation, plus the
 * account control.
 *
 * Signing in is presented as optional, because it is: the screener works signed out, and
 * the only thing an account changes is where the watchlist and settings live. Framing it as
 * a gate would misrepresent what the app does without one. Sign-up is reachable from the
 * sign-in modal, so it needs no button of its own.
 */
export function AccountBar({ onOpenSettings }: { onOpenSettings: () => void }) {
  const { preference, setPreference } = useTheme();
  // Only decides whether the link shows; the API answers 404 to a non-admin regardless.
  const isAdmin = useIsAdmin();

  return (
    <div className="ml-auto flex items-center gap-2 text-sm">
      <DropdownMenu.Root>
        <DropdownMenu.Trigger className="flex items-center gap-1.5 rounded border border-[var(--color-border-subtle)] px-2 py-1 text-[12px] text-[var(--color-text-secondary)] hover:bg-[var(--color-surface-hover)] hover:text-[var(--color-text-primary)] data-[state=open]:bg-[var(--color-surface-hover)]">
          Menu
          <span aria-hidden="true" className="text-[9px] text-[var(--color-text-faint)]">
            ▾
          </span>
        </DropdownMenu.Trigger>

        <DropdownMenu.Portal>
          <DropdownMenu.Content
            align="end"
            sideOffset={6}
            className="z-50 min-w-[13rem] rounded border border-[var(--color-border-strong)] bg-[var(--color-surface-raised)] p-1 shadow-[0_8px_24px_var(--color-modal-shadow)]"
          >
            <DropdownMenu.Item className={itemClass} onSelect={onOpenSettings}>
              Settings
              <span className="mono text-[10px] text-[var(--color-text-faint)]">S</span>
            </DropdownMenu.Item>

            <DropdownMenu.Separator className={separatorClass} />
            <DropdownMenu.Label className={labelClass}>Theme</DropdownMenu.Label>
            <DropdownMenu.RadioGroup
              value={preference}
              onValueChange={(value) => setPreference(value as ThemePreference)}
            >
              {THEME_CYCLE.map((option) => (
                <DropdownMenu.RadioItem
                  key={option}
                  value={option}
                  // Keep the menu open so the change is visible before the user moves on.
                  onSelect={(event) => event.preventDefault()}
                  className={itemClass}
                >
                  {themeLabel[option]}
                  <DropdownMenu.ItemIndicator className="text-[var(--color-accent)]">
                    ✓
                  </DropdownMenu.ItemIndicator>
                </DropdownMenu.RadioItem>
              ))}
            </DropdownMenu.RadioGroup>

            <DropdownMenu.Separator className={separatorClass} />
            {/* Public market data, so the link is shown signed in or out. */}
            <DropdownMenu.Item asChild className={itemClass}>
              <Link href="/signals">Signals</Link>
            </DropdownMenu.Item>
            <Show when="signed-in">
              <DropdownMenu.Item asChild className={itemClass}>
                <Link href="/paper">Paper trading</Link>
              </DropdownMenu.Item>
              <DropdownMenu.Item asChild className={itemClass}>
                <Link href="/settings/telegram">Telegram</Link>
              </DropdownMenu.Item>
              {isAdmin && (
                <DropdownMenu.Item asChild className={itemClass}>
                  <Link href="/admin">Admin</Link>
                </DropdownMenu.Item>
              )}
            </Show>

            <DropdownMenu.Separator className={separatorClass} />
            <p className="px-2 py-1 text-[11px] text-[var(--color-text-faint)]">
              <Show when="signed-in">Watchlist synced</Show>
              <Show when="signed-out">Watchlist saved on this device</Show>
            </p>
          </DropdownMenu.Content>
        </DropdownMenu.Portal>
      </DropdownMenu.Root>

      <Show when="signed-out">
        <SignInButton mode="modal">
          <button
            type="button"
            className="rounded border border-[var(--color-border-subtle)] px-2 py-1 text-[12px] hover:bg-[var(--color-surface-hover)]"
          >
            Sign in
          </button>
        </SignInButton>
      </Show>
      <Show when="signed-in">
        <UserButton />
      </Show>
    </div>
  );
}
