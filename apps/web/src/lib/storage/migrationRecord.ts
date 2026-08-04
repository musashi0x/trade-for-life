import type { StorageLike } from './persistence';

/**
 * What has happened to the first-sign-in migration offer for one account.
 *
 * Recorded per account rather than per device: a user who declines on their laptop has said
 * something about that account, and re-asking on the same laptop would be nagging. A user
 * who signs in on a second device with its own local watchlist has not been asked yet, and
 * should be.
 */
export type MigrationDecision = 'migrated' | 'declined';

const KEY_PREFIX = 'tfl.migration.v1.';

function key(userId: string): string {
  return KEY_PREFIX + userId;
}

function browserStorage(): StorageLike | null {
  try {
    if (typeof window === 'undefined' || !window.localStorage) return null;
    return window.localStorage;
  } catch {
    // Storage can throw outright when blocked by browser privacy settings.
    return null;
  }
}

/**
 * Reads the recorded decision, or null when this account has never been asked.
 *
 * Unreadable storage reads as "never asked". That errs towards offering the migration
 * again, which costs a dismissable prompt; erring the other way would silently strand a
 * user's watchlist on a device forever.
 */
export function readDecision(
  userId: string,
  storage: StorageLike | null = browserStorage(),
): MigrationDecision | null {
  if (!storage || !userId) return null;
  try {
    const value = storage.getItem(key(userId));
    return value === 'migrated' || value === 'declined' ? value : null;
  } catch {
    return null;
  }
}

/**
 * Records a decision.
 *
 * A failed write is swallowed: the consequence is being asked once more, which is a far
 * better failure than blocking the migration on storage that is refusing writes.
 */
export function writeDecision(
  userId: string,
  decision: MigrationDecision,
  storage: StorageLike | null = browserStorage(),
): void {
  if (!storage || !userId) return;
  try {
    storage.setItem(key(userId), decision);
  } catch {
    // Intentionally ignored; see above.
  }
}

/**
 * Whether the prompt should be shown.
 *
 * Migration is offered only when there is something to migrate and somewhere empty to put
 * it. Uploading over an account that already holds a watchlist would let one device's stale
 * local copy overwrite what the user curated somewhere else.
 */
export function shouldOfferMigration(options: {
  userId: string;
  localSymbolCount: number;
  accountEmpty: boolean;
  storage?: StorageLike | null;
}): boolean {
  const { userId, localSymbolCount, accountEmpty } = options;
  if (!userId || localSymbolCount === 0 || !accountEmpty) return false;
  return readDecision(userId, options.storage ?? browserStorage()) === null;
}
