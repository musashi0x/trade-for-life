'use client';

import { Component, type ReactNode } from 'react';
import { getErrorReporter, installGlobalErrorHandlers } from '@/lib/errors';

interface ErrorBoundaryProps {
  children: ReactNode;
}

interface ErrorBoundaryState {
  failed: boolean;
}

/**
 * Catches a render failure and shows something a user can act on.
 *
 * Without it React unmounts the whole tree on an uncaught render error, leaving a blank
 * page: the user learns nothing, and neither do we, because the failure never leaves the
 * browser it happened in.
 *
 * It also installs the global handlers. The boundary catches what React throws during
 * render; those catch everything outside the tree. Mounting them together means the two
 * halves of "the app broke" cannot be wired up separately, with one of them forgotten.
 */
export class ErrorBoundary extends Component<ErrorBoundaryProps, ErrorBoundaryState> {
  state: ErrorBoundaryState = { failed: false };

  private uninstall: (() => void) | null = null;

  static getDerivedStateFromError(): ErrorBoundaryState {
    return { failed: true };
  }

  componentDidMount(): void {
    this.uninstall = installGlobalErrorHandlers();
  }

  componentWillUnmount(): void {
    this.uninstall?.();
    this.uninstall = null;
  }

  componentDidCatch(error: unknown): void {
    // React's `errorInfo.componentStack` is deliberately not sent. The report schema is an
    // allowlist, and a second stack would have to be added to both sides of the contract
    // before it could travel.
    getErrorReporter().capture(error);
  }

  private retry = (): void => {
    // Re-rendering the same broken tree usually throws again and lands straight back here,
    // which is the point: a transient failure recovers, a broken build visibly does not, and
    // the reporter's dedupe keeps the second attempt from being a second report.
    this.setState({ failed: false });
  };

  private reload = (): void => {
    window.location.reload();
  };

  render(): ReactNode {
    if (!this.state.failed) return this.props.children;

    return (
      <main className="mx-auto flex max-w-2xl flex-col gap-4 p-8">
        <div
          role="alert"
          className="flex flex-col gap-3 rounded border border-[var(--color-down)] p-4"
        >
          <h1 className="text-lg font-semibold text-[var(--color-down)]">
            The screener stopped rendering
          </h1>
          <p className="text-sm text-[var(--color-text-muted)]">
            The failure has been reported. Nothing on your watchlist was changed — it is
            stored on the server when you are signed in and in this browser when you are not.
          </p>
          <div className="flex gap-2">
            <button
              type="button"
              onClick={this.retry}
              className="rounded border border-[var(--color-border-subtle)] px-3 py-1 text-sm"
            >
              Try again
            </button>
            <button
              type="button"
              onClick={this.reload}
              className="rounded border border-[var(--color-border-subtle)] px-3 py-1 text-sm"
            >
              Reload the page
            </button>
          </div>
        </div>
      </main>
    );
  }
}
