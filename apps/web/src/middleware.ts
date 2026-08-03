import { clerkMiddleware } from '@clerk/nextjs/server';

/**
 * Clerk's middleware, which keeps the session token fresh and makes `auth()` available.
 *
 * Nothing here is protected. The screener works signed out — that is the point of the
 * anonymous mode — and the data worth protecting lives behind the Go API, which verifies
 * the token itself rather than trusting that a page rendered. Protecting routes here would
 * be a second, weaker copy of an authorization decision that is already made server-side.
 */
export default clerkMiddleware();

export const config = {
  matcher: [
    // Everything except static assets and Next's internals.
    '/((?!_next|[^?]*\\.(?:html?|css|js(?!on)|jpe?g|webp|png|gif|svg|ttf|woff2?|ico|csv|docx?|xlsx?|zip|webmanifest)).*)',
    '/(api|trpc)(.*)',
  ],
};
