import { describe, expect, it, vi } from 'vitest';
import { ErrorReporter, REPEAT_INTERVAL_MS } from './reporter';

interface Sent {
  url: string;
  init: RequestInit;
  body: Record<string, unknown>;
}

/** Records what the reporter put on the wire, which is the only thing worth asserting on. */
function recorder() {
  const sent: Sent[] = [];
  const fetchImpl = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    sent.push({
      url: String(input),
      init: init ?? {},
      body: JSON.parse(String(init?.body ?? '{}')) as Record<string, unknown>,
    });
    return new Response(null, { status: 202 });
  });
  return { sent, fetchImpl: fetchImpl as unknown as typeof fetch };
}

describe('ErrorReporter', () => {
  it('sends one report carrying only the fields in the contract', async () => {
    const { sent, fetchImpl } = recorder();
    const reporter = new ErrorReporter({
      fetchImpl,
      baseUrl: 'https://api.example.com',
      build: 'abc123',
      currentPath: () => '/screener',
    });

    reporter.capture(new TypeError('cannot read x of undefined'));

    expect(sent).toHaveLength(1);
    expect(sent[0]!.url).toBe('https://api.example.com/v1/client-errors');
    expect(sent[0]!.init.method).toBe('POST');
    expect(Object.keys(sent[0]!.body).sort()).toEqual([
      'build',
      'count',
      'message',
      'path',
      'stack',
    ]);
    expect(sent[0]!.body.message).toBe('TypeError: cannot read x of undefined');
    expect(sent[0]!.body.build).toBe('abc123');
    expect(sent[0]!.body.path).toBe('/screener');
    expect(sent[0]!.body.count).toBe(1);
  });

  it('reports a repeated error once', () => {
    const { sent, fetchImpl } = recorder();
    const reporter = new ErrorReporter({ fetchImpl, now: () => 1_000 });

    const throwing = () => {
      throw new Error('render failed');
    };
    for (let i = 0; i < 25; i++) {
      try {
        throwing();
      } catch (error) {
        reporter.capture(error);
      }
    }

    expect(sent).toHaveLength(1);
    expect(sent[0]!.body.count).toBe(1);
  });

  // The count is what makes a suppressed repeat recoverable: without it a loop and a
  // one-off look identical in the logs.
  it('carries the accumulated count onto the next send', () => {
    const { sent, fetchImpl } = recorder();
    let clock = 0;
    const reporter = new ErrorReporter({ fetchImpl, now: () => clock });

    const error = new Error('render failed');
    reporter.capture(error);
    for (let i = 0; i < 9; i++) reporter.capture(error);

    clock += REPEAT_INTERVAL_MS + 1;
    reporter.capture(error);

    expect(sent).toHaveLength(2);
    expect(sent[1]!.body.count).toBe(10);
  });

  it('flushes uncounted repeats when the page goes away', () => {
    const { sent, fetchImpl } = recorder();
    const reporter = new ErrorReporter({ fetchImpl, now: () => 0 });

    const error = new Error('render failed');
    reporter.capture(error);
    reporter.capture(error);
    reporter.capture(error);
    reporter.flush();

    expect(sent).toHaveLength(2);
    expect(sent[1]!.body.count).toBe(2);

    // A second flush with nothing pending must not manufacture a report.
    reporter.flush();
    expect(sent).toHaveLength(2);
  });

  it('stops sending at the per-session cap', () => {
    const { sent, fetchImpl } = recorder();
    const reporter = new ErrorReporter({ fetchImpl, maxPerSession: 3 });

    for (let i = 0; i < 20; i++) reporter.capture(new Error(`distinct failure ${i}`));

    expect(sent).toHaveLength(3);
    expect(reporter.sentCount).toBe(3);
  });

  it('distinguishes different errors', () => {
    const { sent, fetchImpl } = recorder();
    const reporter = new ErrorReporter({ fetchImpl });

    reporter.capture(new Error('first'));
    reporter.capture(new Error('second'));

    expect(sent).toHaveLength(2);
  });

  // A reporter that can throw while reporting an error is a loop: the throw reaches the
  // global handler, which calls the reporter, which throws.
  it('swallows a transport that throws synchronously', () => {
    const fetchImpl = vi.fn(() => {
      throw new Error('blocked by the browser');
    }) as unknown as typeof fetch;
    const reporter = new ErrorReporter({ fetchImpl });

    expect(() => reporter.capture(new Error('render failed'))).not.toThrow();
  });

  it('swallows a transport that rejects', async () => {
    const fetchImpl = vi.fn(async () => {
      throw new Error('network down');
    }) as unknown as typeof fetch;
    const reporter = new ErrorReporter({ fetchImpl });

    const unhandled = vi.fn();
    process.on('unhandledRejection', unhandled);
    reporter.capture(new Error('render failed'));
    await new Promise((resolve) => setTimeout(resolve, 0));
    process.off('unhandledRejection', unhandled);

    expect(unhandled).not.toHaveBeenCalled();
  });

  it('attaches the correlation identifier of a failed API call', () => {
    const { sent, fetchImpl } = recorder();
    const reporter = new ErrorReporter({ fetchImpl });

    // Shaped like the API client's ApiError, matched structurally rather than by class.
    const apiError = Object.assign(new Error('an unexpected error occurred'), {
      status: 500,
      code: 'internal_error',
      details: { request_id: '018f-3a2b', retry_after_seconds: 3 },
    });
    reporter.capture(apiError);

    expect(sent[0]!.body.requestId).toBe('018f-3a2b');
    // Only the identifier travels; the rest of the envelope is the server's own record.
    expect(JSON.stringify(sent[0]!.body)).not.toContain('retry_after_seconds');
  });

  it('ignores a correlation identifier that is not a string', () => {
    const { sent, fetchImpl } = recorder();
    const reporter = new ErrorReporter({ fetchImpl });

    reporter.capture(Object.assign(new Error('boom'), { details: { request_id: { a: 1 } } }));

    expect(sent[0]!.body.requestId).toBeUndefined();
  });
});

/**
 * The whole point of the endpoint's schema is that a report cannot become an exfiltration
 * channel. These assert the client half of that: the reporter never reaches for the things
 * it must not send, so there is nothing to strip on the way out.
 */
describe('a report never carries user data', () => {
  const secrets = [
    'sess_live_secret_token',
    'tfl.watchlist.v2',
    'SOLUSDT',
    'a-response-body-field',
  ];

  const allowedFields = ['message', 'stack', 'build', 'path', 'requestId', 'count'];

  function assertNothingLeaked(sent: Sent[]) {
    expect(sent.length).toBeGreaterThan(0);
    const wire = JSON.stringify(sent);
    for (const secret of secrets) expect(wire).not.toContain(secret);
    for (const record of sent) {
      for (const field of Object.keys(record.body)) expect(allowedFields).toContain(field);
      expect(new Headers(record.init.headers).get('authorization')).toBeNull();
    }
  }

  it('does not read local storage, the watchlist, or the session', () => {
    const { sent, fetchImpl } = recorder();

    const store: Record<string, string> = {
      'tfl.watchlist.v2': JSON.stringify({ symbols: ['SOLUSDT'] }),
      'clerk.session': 'sess_live_secret_token',
    };
    const previous = Reflect.get(globalThis, 'localStorage') as unknown;
    Object.defineProperty(globalThis, 'localStorage', {
      configurable: true,
      value: {
        getItem: (key: string) => store[key] ?? null,
        key: (index: number) => Object.keys(store)[index] ?? null,
        get length() {
          return Object.keys(store).length;
        },
      },
    });

    try {
      const reporter = new ErrorReporter({ fetchImpl, currentPath: () => '/' });
      reporter.capture(new Error('render failed'));
      assertNothingLeaked(sent);
    } finally {
      if (previous === undefined) {
        Reflect.deleteProperty(globalThis, 'localStorage');
      } else {
        Object.defineProperty(globalThis, 'localStorage', {
          configurable: true,
          value: previous,
        });
      }
    }
  });

  it('does not serialize properties hung off the thrown error', () => {
    const { sent, fetchImpl } = recorder();
    const reporter = new ErrorReporter({ fetchImpl });

    reporter.capture(
      Object.assign(new Error('request failed'), {
        token: 'sess_live_secret_token',
        requestBody: { symbols: ['SOLUSDT'] },
        responseBody: { field: 'a-response-body-field' },
      }),
    );

    assertNothingLeaked(sent);
  });

  // A rejected promise commonly carries a whole Response or a parsed body. Stringifying it
  // is what keeps that out of the report; serializing it would put a response body on the
  // one endpoint that must never carry one.
  it('stringifies a non-Error rejection instead of serializing it', () => {
    const { sent, fetchImpl } = recorder();
    const reporter = new ErrorReporter({ fetchImpl });

    reporter.capture({
      status: 500,
      body: { field: 'a-response-body-field', symbols: ['SOLUSDT'] },
      token: 'sess_live_secret_token',
    });

    expect(sent[0]!.body.message).toBe('[object Object]');
    assertNothingLeaked(sent);
  });

  it('sends the page path and not the query string', () => {
    const { sent, fetchImpl } = recorder();
    const reporter = new ErrorReporter({
      fetchImpl,
      currentPath: () => '/screener',
    });

    reporter.capture(new Error('boom'));

    expect(sent[0]!.body.path).toBe('/screener');
    expect(String(sent[0]!.body.path)).not.toContain('?');
  });
});
