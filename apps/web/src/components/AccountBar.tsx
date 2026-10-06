'use client';

// `Show` replaced the v6 `SignedIn`/`SignedOut` components in @clerk/nextjs v7.
import Link from 'next/link';
import { Show, SignInButton, SignUpButton, UserButton } from '@clerk/nextjs';

/**
 * The signed-in and signed-out states of the header.
 *
 * Signing in is presented as optional, because it is: the screener works signed out, and
 * the only thing an account changes is where the watchlist and settings live. Framing it as
 * a gate would misrepresent what the app does without one.
 */
export function AccountBar() {
  return (
    <div className="ml-auto flex items-center gap-2 text-sm">
      {/* Public market data, so the link is shown signed in or out. */}
      <Link
        href="/signals"
        className="rounded border border-[var(--color-border-subtle)] px-2 py-1 hover:bg-[var(--color-surface-hover)]"
      >
        Signals
      </Link>
      <Show when="signed-out">
        <span className="text-[var(--color-text-muted)]">
          Watchlist saved on this device
        </span>
        <SignInButton mode="modal">
          <button
            type="button"
            className="rounded border border-[var(--color-border-subtle)] px-2 py-1 hover:bg-[var(--color-surface-hover)]"
          >
            Sign in
          </button>
        </SignInButton>
        <SignUpButton mode="modal">
          <button
            type="button"
            className="rounded border border-[var(--color-border-subtle)] px-2 py-1 hover:bg-[var(--color-surface-hover)]"
          >
            Create account
          </button>
        </SignUpButton>
      </Show>

      <Show when="signed-in">
        <span className="text-[var(--color-text-muted)]">Watchlist synced</span>
        <Link
          href="/paper"
          className="rounded border border-[var(--color-border-subtle)] px-2 py-1 hover:bg-[var(--color-surface-hover)]"
        >
          Paper trading
        </Link>
        <Link
          href="/settings/telegram"
          className="rounded border border-[var(--color-border-subtle)] px-2 py-1 hover:bg-[var(--color-surface-hover)]"
        >
          Telegram
        </Link>
        <UserButton />
      </Show>
    </div>
  );
}
