import type { ClientErrorReport } from '@/types';

/**
 * Base URL of the Go API.
 *
 * Read from the environment here rather than imported from the API client. The reporter
 * exists to report failures in the rest of the app, including that client, so it must not be
 * able to be taken down by one — a module it imports is a module whose load-time failure it
 * cannot report.
 */
const API_BASE_URL =
  process.env.NEXT_PUBLIC_API_BASE_URL?.replace(/\/$/, '') ?? 'http://localhost:8080';

/**
 * The build the browser is running, so a report resolves to a deploy.
 *
 * `NEXT_PUBLIC_BUILD_ID` is inlined at build time; a build that does not set it reports
 * `dev`, which is honest rather than wrong. deploy/compose.yml sets it from `VERSION`, the
 * short git commit.
 */
export const BUILD_ID = process.env.NEXT_PUBLIC_BUILD_ID ?? 'dev';

const REPORT_PATH = '/v1/client-errors';

/**
 * Sends per session. A page broken in twenty ways has already said everything the
 * twenty-first report would, and the cap is what stops a render loop from turning one bug
 * into a sustained write to someone else's log budget.
 */
export const MAX_REPORTS_PER_SESSION = 20;

/**
 * Minimum gap between two sends of the same fingerprint. Occurrences inside the gap are
 * counted and ride along on the next send rather than each becoming a request.
 */
export const REPEAT_INTERVAL_MS = 60_000;

/**
 * Stacks are cut here as well as on the server. The server's body cap is small, and a report
 * refused for size records nothing at all — losing the whole report to keep the tail of a
 * stack would be the wrong trade.
 */
const MAX_STACK_LENGTH = 4_000;
const MAX_MESSAGE_LENGTH = 1_000;

/** What the caller knows about where the error came from. */
export interface ReportContext {
  /** Overrides the current page path, for a failure raised outside a page. */
  path?: string;
}

export interface ErrorReporterOptions {
  baseUrl?: string;
  fetchImpl?: typeof fetch;
  build?: string;
  maxPerSession?: number;
  repeatIntervalMs?: number;
  now?: () => number;
  /** The page path. Defaults to the browser's, and returns undefined off the browser. */
  currentPath?: () => string | undefined;
}

interface Occurrence {
  /** Occurrences since the last send, waiting to be counted onto the next one. */
  pending: number;
  lastSentAt: number;
  /** The most recent report for this fingerprint, so a flush has something to send. */
  report: ClientErrorReport;
}

/**
 * Reports client errors to the API.
 *
 * Two rules shape everything here. The first is that the reporter never throws: it is
 * reached from an error path, and an error raised while reporting an error is routed back
 * into the reporter by the global handlers, which is a loop. Every entry point swallows.
 *
 * The second is that a report carries only what the contract names. Nothing is spread,
 * nothing is serialized wholesale, and no ambient state — the session token, local storage,
 * the watchlist, the body of the request that failed — is ever read. What cannot be reached
 * cannot be leaked.
 */
export class ErrorReporter {
  private readonly baseUrl: string;
  private readonly fetchImpl: typeof fetch | undefined;
  private readonly build: string;
  private readonly maxPerSession: number;
  private readonly repeatIntervalMs: number;
  private readonly now: () => number;
  private readonly currentPath: () => string | undefined;

  private readonly seen = new Map<string, Occurrence>();
  private sent = 0;

  /** Guards against re-entry while a capture is in progress. */
  private reporting = false;

  constructor(options: ErrorReporterOptions = {}) {
    this.baseUrl = (options.baseUrl ?? API_BASE_URL).replace(/\/$/, '');
    this.fetchImpl = options.fetchImpl ?? globalThis.fetch?.bind(globalThis);
    this.build = options.build ?? BUILD_ID;
    this.maxPerSession = options.maxPerSession ?? MAX_REPORTS_PER_SESSION;
    this.repeatIntervalMs = options.repeatIntervalMs ?? REPEAT_INTERVAL_MS;
    this.now = options.now ?? (() => Date.now());
    this.currentPath =
      options.currentPath ??
      (() => (typeof window === 'undefined' ? undefined : window.location.pathname));
  }

  /** How many reports have been sent this session. Exposed so a test can assert the cap. */
  get sentCount(): number {
    return this.sent;
  }

  /**
   * Records an error and sends it if it is new enough to be worth sending.
   *
   * Returns nothing and awaits nothing: a caller on an error path must not be made to handle
   * a second failure, and a caller in `componentDidCatch` cannot await at all.
   */
  capture(error: unknown, context: ReportContext = {}): void {
    if (this.reporting) return;
    this.reporting = true;
    try {
      this.record(error, context);
    } catch {
      // Deliberately silent. A console line here is the one thing a user in a broken tab
      // does not need, and rethrowing would land back in the global handler that called us.
    } finally {
      this.reporting = false;
    }
  }

  /**
   * Sends the occurrences that accumulated since the last send of each fingerprint.
   *
   * Called as the page goes away, which is the only moment where "send it now even though it
   * repeats" is right: after this there is no next occurrence to carry the count.
   */
  flush(): void {
    try {
      for (const occurrence of this.seen.values()) {
        if (occurrence.pending === 0) continue;
        occurrence.report.count = occurrence.pending;
        occurrence.pending = 0;
        occurrence.lastSentAt = this.now();
        this.send(occurrence.report);
      }
    } catch {
      // See capture: the reporter's own failures are not events.
    }
  }

  private record(error: unknown, context: ReportContext): void {
    const { message, stack } = describe(error);
    if (!message) return;

    const report: ClientErrorReport = {
      message,
      count: 1,
    };
    if (stack) report.stack = stack;
    const path = context.path ?? this.currentPath();
    if (path) report.path = path;
    const requestId = correlationIdOf(error);
    if (requestId) report.requestId = requestId;

    // Separated by a NUL, which cannot occur in a message: any printable separator
    // makes two different errors collide whenever one of them contains it.
    const fingerprint = `${message}\u0000${firstFrame(stack)}`;
    const occurrence = this.seen.get(fingerprint);
    const now = this.now();

    if (!occurrence) {
      // The first occurrence goes immediately rather than waiting to be batched. A batched
      // first report is a report lost when the tab closes, and the tab closing is a common
      // way for the errors worth having to end.
      this.seen.set(fingerprint, { pending: 0, lastSentAt: now, report });
      this.send(report);
      return;
    }

    occurrence.report = report;
    occurrence.pending += 1;
    if (now - occurrence.lastSentAt < this.repeatIntervalMs) return;

    report.count = occurrence.pending;
    occurrence.pending = 0;
    occurrence.lastSentAt = now;
    this.send(report);
  }

  private send(report: ClientErrorReport): void {
    if (this.sent >= this.maxPerSession) return;
    if (!this.fetchImpl) return;
    this.sent += 1;

    // Assembled field by field rather than by spreading the report or the error. A spread is
    // how a field nobody chose ends up on the wire, and this payload is an allowlist.
    const body = JSON.stringify({
      message: report.message,
      stack: report.stack,
      build: this.build,
      path: report.path,
      requestId: report.requestId,
      count: report.count,
    });

    try {
      void this.fetchImpl(`${this.baseUrl}${REPORT_PATH}`, {
        method: 'POST',
        // No Authorization header: the endpoint takes identity from a session cookie-free
        // verified token when one is there, and sending a token from here would put a
        // credential on the one request path designed to be reachable by anyone.
        headers: { 'content-type': 'application/json' },
        body,
        // Lets the request outlive the page, which is what makes the flush on unload work.
        keepalive: true,
      }).catch(() => {
        // The report failed to send. There is nothing to do about it and nothing to retry
        // into: a reporter that retries against a failing API amplifies the outage.
      });
    } catch {
      // A synchronous throw from fetch — a blocked request, a torn-down worker — is the same
      // non-event as a rejected one.
    }
  }
}

/**
 * The first stack frame, which is what separates two errors that share a message.
 *
 * Only the first: the frames below it differ between a render and an event handler for the
 * same bug, and fingerprinting on the whole stack would report one defect as many.
 */
function firstFrame(stack: string | undefined): string {
  if (!stack) return '';
  for (const line of stack.split('\n')) {
    const trimmed = line.trim();
    if (trimmed.startsWith('at ')) return trimmed;
  }
  return '';
}

/**
 * Reduces a thrown value to a message and a stack.
 *
 * A non-Error is stringified rather than serialized. A rejected promise can carry a whole
 * `Response`, a parsed body, or an object holding whatever the app had in hand; JSON-encoding
 * that would put a response body into a report, which is the one thing this endpoint must
 * never carry. `String(value)` on an object yields `[object Object]`, which says little and
 * discloses nothing.
 */
function describe(error: unknown): { message: string; stack?: string } {
  if (error instanceof Error) {
    const name = error.name && error.name !== 'Error' ? `${error.name}: ` : '';
    return {
      message: clamp(`${name}${error.message}`, MAX_MESSAGE_LENGTH),
      stack: error.stack ? clamp(error.stack, MAX_STACK_LENGTH) : undefined,
    };
  }
  if (typeof error === 'string') {
    return { message: clamp(error, MAX_MESSAGE_LENGTH) };
  }
  return { message: clamp(String(error), MAX_MESSAGE_LENGTH) };
}

/**
 * The correlation identifier of the API call that failed, when the error came from one.
 *
 * Read structurally rather than through `instanceof ApiError` so this module keeps no
 * dependency on the API client — see the note on the base URL. Only the identifier is taken;
 * the rest of the envelope's details are the server's business.
 */
function correlationIdOf(error: unknown): string | undefined {
  if (typeof error !== 'object' || error === null) return undefined;
  const details = (error as { details?: unknown }).details;
  if (typeof details !== 'object' || details === null) return undefined;
  const requestId = (details as Record<string, unknown>).request_id;
  return typeof requestId === 'string' ? requestId : undefined;
}

function clamp(value: string, limit: number): string {
  return value.length <= limit ? value : value.slice(0, limit);
}

let shared: ErrorReporter | null = null;

/**
 * The reporter the app uses.
 *
 * A singleton because the dedupe state and the per-session cap are only meaningful across
 * the whole session: a reporter per call site would report the same error once per call site
 * and cap nothing.
 */
export function getErrorReporter(): ErrorReporter {
  shared ??= new ErrorReporter();
  return shared;
}

/** Replaces the shared reporter. For tests, which must not inherit each other's state. */
export function setErrorReporter(reporter: ErrorReporter | null): void {
  shared = reporter;
}
