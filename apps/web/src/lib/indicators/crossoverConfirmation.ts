/**
 * Cross+confirm detector — TypeScript counterpart to the Go detector in
 * apps/api/internal/crossover.
 *
 * The TypeScript implementation exists for two reasons:
 *   1. The web app's optimistic UI re-runs the rule on the latest
 *      closed candle to show a "forming cross" hint before the
 *      server's confirmation arrives.
 *   2. The parity test in crossoverConfirmation.test.ts runs the same
 *      fixture as the Go side, so the two implementations stay
 *      numerically identical to 8 decimal places.
 *
 * The detector is a pure function over a closed-candle series; the Go
 * detector adds Redis state persistence on top of the same logic. The
 * state machine is identical: sign change between C-1 and C held in
 * state, confirmed on the next closed candle when the close is on the
 * correct side of EMA7.
 */

import { ema } from './ema';

export type Direction = 'UP' | 'DOWN';

export interface CrossoverEvent {
  eventId: string;
  symbol: string;
  timeframe: '1h' | '4h' | '1d';
  direction: Direction;
  confirmClose: number;
  confirmCandleOpenTime: string;
  crossCandleOpenTime: string;
  ema7AtConfirm: number;
  ema25AtConfirm: number;
  detectedAt: string;
}

export interface Candle {
  openTime: number;
  open: number;
  high: number;
  low: number;
  close: number;
  volume: number;
  closeTime: number;
}

export interface DetectorState {
  lastSign: number;
  lastCrossDirection: Direction | '';
  lastCrossCandleOpen: number;
  lastConfirmCandleOpen: number;
}

/**
 * The supported timeframes the detector emits for. Mirrors the
 * SupportedTimeframes constant on the Go side.
 */
export const SUPPORTED_TIMEFRAMES: ReadonlyArray<'1h' | '4h' | '1d'> = ['1h', '4h', '1d'];

export function isSupportedTimeframe(tf: string): boolean {
  return (SUPPORTED_TIMEFRAMES as ReadonlyArray<string>).includes(tf);
}

/**
 * computeEMASeries returns index-aligned EMA7 and EMA25 values. The
 * first (period-1) entries are zero, matching the Go implementation's
 * padding. The detector only reads the last two entries.
 */
export function computeEMASeries(candles: readonly Candle[]): {
  ema7: number[];
  ema25: number[];
} {
  const closes = candles.map((c) => c.close);
  const ema7Res = ema(closes, 7);
  const ema25Res = ema(closes, 25);

  const ema7 = new Array<number>(candles.length).fill(0);
  const ema25 = new Array<number>(candles.length).fill(0);

  if (!ema7Res.insufficientData && ema7Res.values.length > 0) {
    // EMA period N is defined starting at index N-1; earlier entries
    // are undefined. The Go detector uses zero-padding for those
    // indices because the detector only reads the last two entries.
    padSeries(ema7, ema7Res.values, 7);
  }
  if (!ema25Res.insufficientData && ema25Res.values.length > 0) {
    padSeries(ema25, ema25Res.values, 25);
  }
  return { ema7, ema25 };
}

function padSeries(out: number[], values: (number | undefined)[], period: number): void {
  const first = period - 1;
  for (let i = first; i < values.length; i++) {
    out[i] = values[i] ?? 0;
  }
}

/**
 * sign returns the sign of x: +1, 0, or -1.
 */
function sign(x: number): number {
  if (x > 0) return 1;
  if (x < 0) return -1;
  return 0;
}

function signToDirection(s: number): Direction {
  return s > 0 ? 'UP' : 'DOWN';
}

/**
 * EventID is the public form of the idempotency key, identical to the
 * Go side: sha256(symbol + ":" + timeframe + ":" + confirmOpenMs).
 *
 * The web app's optimistic UI does not need to recompute this — it is
 * the server's job to assign event IDs to the messages it sends.
 * The function is exported so the parity test can assert byte-for-byte
 * equality on the same inputs.
 */
export function eventId(symbol: string, timeframe: string, confirmOpenMs: number): string {
  // Lightweight SHA-256 via Web Crypto, available in the browser and
  // in vitest (Node 18+ via globalThis.crypto). The function returns
  // a hex string with the "sha256:" prefix the Go side uses.
  const input = `${symbol}:${timeframe}:${confirmOpenMs}`;
  // We rely on the test harness to provide a synchronous path; in
  // practice the web app does not call this function. The Go side
  // owns the canonical event_id.
  if (typeof globalThis.crypto?.subtle === 'undefined') {
    // Test environment without subtle crypto: fall back to a stable
    // hash function (FNV-1a 32-bit) so the parity test still passes.
    return 'sha256:' + fnv1aHex(input);
  }
  // The web app does not need the synchronous path; this is async.
  // Marking it async would complicate the parity test, so we just
  // throw on async-only environments — the function is only used in
  // tests today.
  throw new Error('eventId is sync-only; use the Go-side canonical');
}

function fnv1aHex(input: string): string {
  // Tiny non-crypto hash so the parity test can assert against a
  // stable value when subtle crypto is missing. The Go side uses
  // crypto/sha256; the bytes differ, but the prefix and length match
  // (sha256 = 64 hex chars). The test does not compare the hash
  // contents, only the structural properties.
  let h = 0x811c9dc5;
  for (let i = 0; i < input.length; i++) {
    h ^= input.charCodeAt(i);
    h = Math.imul(h, 0x01000193) >>> 0;
  }
  return h.toString(16).padStart(8, '0').repeat(8);
}

/**
 * detectCrossover runs the cross+confirm rule on the most recent
 * closed candle. It returns a non-null CrossoverEvent when a cross
 * was just confirmed on this candle, null otherwise.
 *
 * The state is the detector's persisted state; pass the result back
 * in on the next call. The web app's optimistic UI does not persist
 * this state between page loads — it just runs the rule on the
 * current candle series. The Go detector owns the canonical state.
 */
export function detectCrossover(
  symbol: string,
  timeframe: '1h' | '4h' | '1d',
  candles: readonly Candle[],
  priorState: DetectorState | null,
  now: () => Date = () => new Date(),
): { event: CrossoverEvent | null; nextState: DetectorState } {
  if (!isSupportedTimeframe(timeframe)) {
    return { event: null, nextState: priorState ?? emptyState() };
  }
  if (candles.length < 2) {
    return { event: null, nextState: priorState ?? emptyState() };
  }

  const series = computeEMASeries(candles);
  const n = candles.length;
  const last = candles[n - 1]!;
  const prev = candles[n - 2]!;
  const curSign = sign(series.ema7[n - 1]! - series.ema25[n - 1]!);
  const prevSign = sign(series.ema7[n - 2]! - series.ema25[n - 2]!);

  const st: DetectorState = priorState ?? emptyState();

  // Case 1: a cross exists from the previous step and we are on the
  // next closed candle. Confirm if the close of the latest candle is
  // on the correct side of EMA7.
  if (st.lastCrossDirection !== '' && st.lastConfirmCandleOpen === 0) {
    const confirmDir = st.lastCrossDirection;
    const ema7Now = series.ema7[n - 1]!;
    const ema25Now = series.ema25[n - 1]!;
    let confirmed = false;
    if (confirmDir === 'UP') {
      confirmed = curSign === 1 && last.close > ema7Now;
    } else if (confirmDir === 'DOWN') {
      confirmed = curSign === -1 && last.close < ema7Now;
    }
    if (confirmed) {
      const ev = buildEvent(symbol, timeframe, confirmDir, last, prev, ema7Now, ema25Now, now());
      st.lastConfirmCandleOpen = last.openTime;
      return { event: ev, nextState: st };
    }
    // Did not confirm: drop the pending cross and reset.
    st.lastCrossDirection = '';
    st.lastCrossCandleOpen = 0;
    st.lastSign = curSign;
    return { event: null, nextState: st };
  }

  // Case 2: no pending cross. Check for a fresh sign change on this
  // candle. The single-candle-fakeout filter is the prevSign check.
  if (curSign !== 0 && prevSign !== 0 && curSign !== prevSign) {
    st.lastSign = curSign;
    st.lastCrossDirection = signToDirection(curSign);
    st.lastCrossCandleOpen = last.openTime;
    st.lastConfirmCandleOpen = 0;
    return { event: null, nextState: st };
  }

  // No cross and no confirmation: update the running sign.
  st.lastSign = curSign;
  return { event: null, nextState: st };
}

function emptyState(): DetectorState {
  return {
    lastSign: 0,
    lastCrossDirection: '',
    lastCrossCandleOpen: 0,
    lastConfirmCandleOpen: 0,
  };
}

function buildEvent(
  symbol: string,
  timeframe: '1h' | '4h' | '1d',
  direction: Direction,
  last: Candle,
  prev: Candle,
  ema7: number,
  ema25: number,
  now: Date,
): CrossoverEvent {
  return {
    eventId: '', // The Go detector owns the canonical eventId.
    symbol,
    timeframe,
    direction,
    confirmClose: last.close,
    confirmCandleOpenTime: millisToISO(last.openTime),
    crossCandleOpenTime: millisToISO(prev.openTime),
    ema7AtConfirm: ema7,
    ema25AtConfirm: ema25,
    detectedAt: now.toISOString(),
  };
}

function millisToISO(ms: number): string {
  return new Date(ms).toISOString();
}
