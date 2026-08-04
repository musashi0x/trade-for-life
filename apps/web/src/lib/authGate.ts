/**
 * Whether this deployment requires a signed-in user.
 *
 * This is the web mirror of the API's `REQUIRE_AUTH`, and it is only a mirror: the page gate
 * decides what gets rendered, while the Go API decides what gets served. Keeping both is not
 * redundancy — a redirect is what makes the product make sense to a visitor, and the API's
 * token check is what actually protects the data. Skipping the second would put the
 * authorization decision in the browser.
 *
 * Server-only: `AUTH_REQUIRED` is deliberately not a `NEXT_PUBLIC_` variable. A build-time
 * public value would be baked into the client bundle, and the one thing worse than a bypass
 * is a bypass that shipped inside JavaScript.
 */

/** Value of `AUTH_REQUIRED` that turns the gate off — anything else is treated as "on". */
const DISABLED = 'false';

/**
 * Resolves the gate against the environment's default.
 *
 * The asymmetry matches the API: unset means "whatever this environment should do", an
 * explicit `true` is honoured everywhere so the gate can be exercised locally, and an
 * explicit `false` is ignored in production rather than obeyed — turning the whole app
 * anonymous should not be reachable by fat-fingering an environment variable.
 */
export function isAuthRequired(
  env: { AUTH_REQUIRED?: string; NODE_ENV?: string } = process.env,
): boolean {
  const production = env.NODE_ENV === 'production';
  const raw = env.AUTH_REQUIRED?.trim().toLowerCase();

  if (raw === undefined || raw === '') return production;
  if (raw === DISABLED) return production;
  return true;
}

/**
 * Routes that stay reachable signed out even when the gate is on.
 *
 * Clerk's own flows have to be, or signing in would require being signed in. The rest are
 * assets a crawler or a browser fetches without a session and which disclose nothing about
 * the market data or an account.
 */
export const PUBLIC_ROUTE_PATTERNS: readonly RegExp[] = [
  /^\/sign-in(?:\/.*)?$/,
  /^\/sign-up(?:\/.*)?$/,
  /^\/favicon\.ico$/,
  /^\/icon$/,
  /^\/apple-icon$/,
  /^\/opengraph-image$/,
  /^\/twitter-image$/,
  /^\/robots\.txt$/,
  /^\/sitemap\.xml$/,
];

export function isPublicRoute(pathname: string): boolean {
  return PUBLIC_ROUTE_PATTERNS.some((pattern) => pattern.test(pathname));
}
