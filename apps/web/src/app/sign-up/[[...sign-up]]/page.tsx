import { SignUp } from '@clerk/nextjs';

/** Catch-all for the same reason as the sign-in route. */
export default function SignUpPage() {
  return (
    <main className="flex min-h-screen items-center justify-center p-6">
      <SignUp />
    </main>
  );
}
