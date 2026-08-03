import { describe, expect, it } from 'vitest';
import { readDecision, shouldOfferMigration, writeDecision } from './migrationRecord';
import type { StorageLike } from './persistence';

function memoryStorage(failWrites = false): StorageLike & { entries: Map<string, string> } {
  const entries = new Map<string, string>();
  return {
    entries,
    getItem: (key) => entries.get(key) ?? null,
    setItem: (key, value) => {
      if (failWrites) throw new Error('storage is full');
      entries.set(key, value);
    },
    removeItem: (key) => void entries.delete(key),
  };
}

const USER = 'user_abc';
const OTHER = 'user_xyz';

describe('migration record', () => {
  it('records and reads a decision per account', () => {
    const storage = memoryStorage();

    expect(readDecision(USER, storage)).toBeNull();

    writeDecision(USER, 'declined', storage);
    expect(readDecision(USER, storage)).toBe('declined');
    // Another account has not been asked, and must still be offered.
    expect(readDecision(OTHER, storage)).toBeNull();
  });

  it('offers the migration when there is something to move into an empty account', () => {
    const storage = memoryStorage();

    expect(
      shouldOfferMigration({ userId: USER, localSymbolCount: 3, accountEmpty: true, storage }),
    ).toBe(true);
  });

  it('never re-offers after a migration', () => {
    const storage = memoryStorage();
    writeDecision(USER, 'migrated', storage);

    expect(
      shouldOfferMigration({ userId: USER, localSymbolCount: 3, accountEmpty: true, storage }),
    ).toBe(false);
  });

  it('does not re-offer after a decline', () => {
    const storage = memoryStorage();
    writeDecision(USER, 'declined', storage);

    expect(
      shouldOfferMigration({ userId: USER, localSymbolCount: 3, accountEmpty: true, storage }),
    ).toBe(false);
  });

  // Uploading over an account that already has a watchlist would let one device's stale
  // copy overwrite what the user curated somewhere else.
  it('does not offer when the account already holds a watchlist', () => {
    const storage = memoryStorage();

    expect(
      shouldOfferMigration({ userId: USER, localSymbolCount: 3, accountEmpty: false, storage }),
    ).toBe(false);
  });

  it('does not offer when there is nothing local to move', () => {
    const storage = memoryStorage();

    expect(
      shouldOfferMigration({ userId: USER, localSymbolCount: 0, accountEmpty: true, storage }),
    ).toBe(false);
  });

  // Being asked once more is a far better failure than blocking the migration on storage
  // that is refusing writes.
  it('treats unwritable storage as never asked rather than failing', () => {
    const storage = memoryStorage(true);

    writeDecision(USER, 'declined', storage);

    expect(
      shouldOfferMigration({ userId: USER, localSymbolCount: 3, accountEmpty: true, storage }),
    ).toBe(true);
  });
});
