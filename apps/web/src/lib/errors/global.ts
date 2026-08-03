import { getErrorReporter, type ErrorReporter } from './reporter';

/**
 * Routes errors that escape React through the reporter.
 *
 * The error boundary sees only what React throws while rendering. Everything else — an
 * event handler, a timer, a rejected promise from the API client — reaches neither the
 * boundary nor any `catch` the app wrote, and is exactly the class of failure that is
 * otherwise invisible in a browser we do not have access to.
 *
 * Returns the uninstaller. Listeners are added rather than `window.onerror` being assigned,
 * because assignment silently replaces whatever set it first — Next's dev overlay among
 * them — and a reporter that works by removing someone else's handler is a trade nobody
 * agreed to.
 */
export function installGlobalErrorHandlers(
  reporter: ErrorReporter = getErrorReporter(),
): () => void {
  if (typeof window === 'undefined') return () => {};

  const onError = (event: ErrorEvent) => {
    // `error` is absent when the exception crossed an origin the page cannot read; the
    // message is all there is, and it is still worth having.
    reporter.capture(event.error ?? event.message);
  };
  const onRejection = (event: PromiseRejectionEvent) => {
    reporter.capture(event.reason);
  };
  // pagehide rather than unload: unload does not fire on a mobile tab discard, which is a
  // common way for a session carrying uncounted repeats to end.
  const onPageHide = () => {
    reporter.flush();
  };

  window.addEventListener('error', onError);
  window.addEventListener('unhandledrejection', onRejection);
  window.addEventListener('pagehide', onPageHide);

  return () => {
    window.removeEventListener('error', onError);
    window.removeEventListener('unhandledrejection', onRejection);
    window.removeEventListener('pagehide', onPageHide);
  };
}
