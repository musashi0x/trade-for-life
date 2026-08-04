import { describe, expect, it } from 'vitest';
import { isAuthRequired, isPublicRoute } from './authGate';

describe('isAuthRequired', () => {
  it('defaults by environment', () => {
    expect(isAuthRequired({ NODE_ENV: 'production' })).toBe(true);
    expect(isAuthRequired({ NODE_ENV: 'development' })).toBe(false);
    expect(isAuthRequired({ NODE_ENV: 'test' })).toBe(false);
  });

  it('treats an empty value as unset', () => {
    expect(isAuthRequired({ NODE_ENV: 'development', AUTH_REQUIRED: '' })).toBe(false);
    expect(isAuthRequired({ NODE_ENV: 'development', AUTH_REQUIRED: '   ' })).toBe(false);
    expect(isAuthRequired({ NODE_ENV: 'production', AUTH_REQUIRED: '' })).toBe(true);
  });

  it('lets development opt in, so the gate can be exercised before it ships', () => {
    expect(isAuthRequired({ NODE_ENV: 'development', AUTH_REQUIRED: 'true' })).toBe(true);
    expect(isAuthRequired({ NODE_ENV: 'development', AUTH_REQUIRED: 'TRUE' })).toBe(true);
  });

  // Fail closed: a typo must not be the thing that opens the app.
  it('refuses to be turned off in production, whatever the value', () => {
    for (const value of ['false', 'FALSE', 'no', '0', 'off', 'nonsense']) {
      expect(isAuthRequired({ NODE_ENV: 'production', AUTH_REQUIRED: value })).toBe(true);
    }
  });

  it('only honours an explicit false outside production', () => {
    expect(isAuthRequired({ NODE_ENV: 'development', AUTH_REQUIRED: 'false' })).toBe(false);
    // Anything that is not exactly "false" is read as on, so a typo cannot open the app.
    expect(isAuthRequired({ NODE_ENV: 'development', AUTH_REQUIRED: 'fales' })).toBe(true);
  });
});

describe('isPublicRoute', () => {
  it('keeps the sign-in and sign-up flows reachable', () => {
    // Otherwise signing in would require being signed in.
    expect(isPublicRoute('/sign-in')).toBe(true);
    expect(isPublicRoute('/sign-in/factor-one')).toBe(true);
    expect(isPublicRoute('/sign-up')).toBe(true);
    expect(isPublicRoute('/sign-up/verify-email-address')).toBe(true);
  });

  it('keeps the metadata assets reachable', () => {
    for (const path of ['/favicon.ico', '/icon', '/apple-icon', '/opengraph-image', '/robots.txt']) {
      expect(isPublicRoute(path)).toBe(true);
    }
  });

  it('gates everything else, including paths that merely start like a public one', () => {
    for (const path of ['/', '/scanner', '/sign-in-secrets', '/api/watchlist', '/iconography']) {
      expect(isPublicRoute(path)).toBe(false);
    }
  });
});
