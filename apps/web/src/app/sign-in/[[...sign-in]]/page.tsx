import { SignIn } from '@clerk/nextjs';

/**
 * Catch-all so Clerk can own its own sub-routes — verification, factor two, recovery — and
 * add more without this app needing a route for each.
 */
export default function SignInPage() {
  return (
    <main className="flex min-h-screen items-center justify-center p-6">
      <SignIn />
    </main>
  );
}
