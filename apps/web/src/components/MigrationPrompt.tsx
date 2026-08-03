'use client';

import { useAuth } from '@clerk/nextjs';
import { useCallback, useMemo, useState } from 'react';
import { accountStore } from '@/lib/storage/accountStore';
import { shouldOfferMigration, writeDecision } from '@/lib/storage/migrationRecord';

/**
 * Offers to upload a device's local watchlist the first time its owner signs in.
 *
 * It only appears when there is something to move and the account is empty. Uploading over
 * an account that already holds a watchlist would let one device's stale copy overwrite
 * what the user curated somewhere else, so that case is left alone entirely.
 *
 * The local copy is never cleared. Keeping it means a failed upload costs nothing and a
 * later sign-out still finds the watchlist where it was.
 */
export function MigrationPrompt({
  mode,
  accountEmpty,
  loading,
}: {
  mode: 'anonymous' | 'account';
  accountEmpty: boolean;
  loading: boolean;
}) {
  const { userId } = useAuth();
  const [dismissed, setDismissed] = useState(false);
  const [busy, setBusy] = useState(false);
  const [failure, setFailure] = useState<string | null>(null);

  const local = useMemo(
    () => (mode === 'account' ? accountStore.localState() : null),
    // Recomputed when the mode flips, which is the only time this matters.
    [mode],
  );

  const offer =
    mode === 'account' &&
    !loading &&
    !dismissed &&
    local !== null &&
    shouldOfferMigration({
      userId: userId ?? '',
      localSymbolCount: local.symbols.length,
      accountEmpty,
    });

  const upload = useCallback(async () => {
    if (!local || !userId) return;
    setBusy(true);
    setFailure(null);

    const outcome = await accountStore.uploadToAccount(local);
    setBusy(false);

    if (!outcome.ok) {
      // Nothing is recorded on failure, so the offer stands and the next attempt — or the
      // next sign-in — asks again rather than silently giving up on the user's watchlist.
      setFailure(outcome.message);
      return;
    }

    writeDecision(userId, 'migrated');
    setDismissed(true);
  }, [local, userId]);

  const decline = useCallback(() => {
    if (userId) writeDecision(userId, 'declined');
    setDismissed(true);
  }, [userId]);

  if (!offer || !local) return null;

  return (
    <section
      role="status"
      className="flex flex-wrap items-center gap-3 rounded border border-[var(--color-border-subtle)] bg-[var(--color-surface-raised)] px-3 py-2 text-sm"
    >
      <span>
        You have {local.symbols.length} watched pair{local.symbols.length === 1 ? '' : 's'} saved
        on this device. Copy them to your account so they follow you to other devices?
      </span>

      {failure && (
        <span className="text-[var(--color-warn)]">Upload failed: {failure}. Try again?</span>
      )}

      <button
        type="button"
        onClick={() => void upload()}
        disabled={busy}
        className="rounded border border-[var(--color-border-subtle)] px-2 py-1 hover:bg-[var(--color-surface-hover)] disabled:opacity-50"
      >
        {busy ? 'Copying…' : failure ? 'Retry' : 'Copy to my account'}
      </button>

      <button
        type="button"
        onClick={decline}
        disabled={busy}
        className="text-xs opacity-70 hover:opacity-100 disabled:opacity-40"
      >
        Not now
      </button>
    </section>
  );
}
