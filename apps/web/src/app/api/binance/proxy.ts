import { NextResponse } from 'next/server';

/**
 * Forwards a Binance public market-data request.
 *
 * The proxy exists to sidestep browser CORS constraints and to let Next cache
 * responses whose lifetime we know. It forwards no credentials — every upstream
 * endpoint used here is public market data.
 */
export async function proxyBinance(
  url: string,
  revalidateSeconds: number,
  /**
   * Optional projection applied before the response is returned. Binance's
   * `exchangeInfo` payload is ~23MB and `ticker/24hr` ~2.5MB, most of which this app
   * never reads — projecting server-side keeps both inside Next's 2MB cache limit and
   * cuts what crosses the wire by more than an order of magnitude.
   */
  project?: (body: unknown) => unknown,
): Promise<Response> {
  try {
    const upstream = await fetch(
      url,
      project
        ? // A projected endpoint's raw payload is far over Next's 2MB data-cache limit,
          // so caching the upstream fetch would only fail noisily. The route's own
          // `revalidate` caches the small projected response instead.
          { headers: { accept: 'application/json' }, cache: 'no-store' }
        : { headers: { accept: 'application/json' }, next: { revalidate: revalidateSeconds } },
    );

    // Rate-limit signals must reach the client untouched so its queue can back off.
    if (upstream.status === 429 || upstream.status === 418) {
      const retryAfter = upstream.headers.get('retry-after');
      return NextResponse.json(
        { error: 'binance_rate_limited', status: upstream.status },
        {
          status: upstream.status,
          headers: retryAfter ? { 'retry-after': retryAfter } : undefined,
        },
      );
    }

    if (!upstream.ok) {
      return NextResponse.json(
        { error: 'binance_error', status: upstream.status },
        { status: upstream.status },
      );
    }

    const body = await upstream.json();
    return NextResponse.json(project ? project(body) : body, {
      headers: {
        'cache-control': `public, max-age=0, s-maxage=${revalidateSeconds}, stale-while-revalidate=30`,
      },
    });
  } catch {
    return NextResponse.json({ error: 'binance_unreachable' }, { status: 502 });
  }
}
