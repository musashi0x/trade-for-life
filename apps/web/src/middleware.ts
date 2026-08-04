import { clerkMiddleware } from '@clerk/nextjs/server';
import { isAuthRequired, isPublicRoute } from '@/lib/authGate';

/**
 * Clerk's middleware, which keeps the session token fresh and makes `auth()` available.
 *
 * When the deployment requires authentication it also redirects a signed-out visitor to the
 * sign-in page. That redirect is a product decision, not the security boundary: the data
 * worth protecting lives behind the Go API, which verifies the token on every request and
 * gates its own endpoints with the same setting. Treating this file as the authorization
 * decision would be trusting the browser to enforce it.
 *
 * With the gate off — a developer's machine by default — nothing here is protected and the
 * screener works signed out, which is the point of the anonymous mode.
 */
const authRequired = isAuthRequired();

export default clerkMiddleware(async (auth, request) => {
  if (!authRequired) return;
  if (isPublicRoute(request.nextUrl.pathname)) return;

  // `protect()` redirects a signed-out browser to the sign-in page and answers a signed-out
  // fetch with 401, which is the right behaviour for each kind of caller.
  await auth.protect();
});

export const config = {
  matcher: [
    // Everything except static assets and Next's internals.
    '/((?!_next|[^?]*\\.(?:html?|css|js(?!on)|jpe?g|webp|png|gif|svg|ttf|woff2?|ico|csv|docx?|xlsx?|zip|webmanifest)).*)',
    '/(api|trpc)(.*)',
  ],
};
