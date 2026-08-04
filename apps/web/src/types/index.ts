/**
 * The domain types live in `@trade-for-life/contracts` so the Go API and this app agree on
 * one definition. This re-export keeps the existing `@/types` import path working.
 *
 * `export type *` erases at build time, so nothing here reaches the runtime bundle.
 */
export type * from '@trade-for-life/contracts';
