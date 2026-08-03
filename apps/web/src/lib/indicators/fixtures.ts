import type { Candle } from '@/types';
import {
  closesOf,
  makeCandles as makeGoldenCandles,
  series as goldenSeries,
} from '@trade-for-life/fixtures';

/**
 * Test inputs, served from the frozen golden vectors in `@trade-for-life/fixtures`.
 *
 * These functions keep the signatures of the procedural generators they replaced (now in
 * `generators.ts`, used only by the fixture generator script) so the existing suites call
 * them unchanged — but the data now comes from the same JSON the Go suite reads. That is
 * the point: if the two languages disagree, they disagree about identical input.
 *
 * An argument combination that has not been pinned into the goldens throws rather than
 * silently computing a series Go has never seen. Adding a new test shape means adding it
 * to the generator script and regenerating, which is the fixture-first discipline the
 * parity guarantee depends on.
 */

const HOUR = 60 * 60_000;

/**
 * Maps a generator call to the golden series it was frozen as. The key is the call written
 * out with every argument explicit, including defaults.
 */
const PINNED = new Map<string, string>([
  ['flatCloses(300,100)', 'flat_300'],
  ['monotonicUp(10,100,1)', 'monotonic_up_10'],
  ['monotonicUp(120,100,1)', 'monotonic_up_120'],
  ['monotonicUp(150,100,1)', 'monotonic_up_150'],
  ['monotonicUp(249,100,1)', 'monotonic_up_249'],
  ['monotonicUp(260,100,1)', 'monotonic_up_260'],
  ['monotonicUp(300,100,1)', 'monotonic_up_300'],
  ['monotonicDown(300,2000,1)', 'monotonic_down_300'],
  ['monotonicDown(280,2000,2)', 'monotonic_down_280_step2'],
  ['monotonicDown(300,2000,2)', 'monotonic_down_300_step2'],
  ['downThenUp(100,12,200)', 'down_then_up_100_12'],
  ['upThenDown(100,12,100)', 'up_then_down_100_12'],
  ['ribbonFlipUp(260,28,2000)', 'ribbon_flip_up'],
  ['ribbonFlipUp(260,32,2000)', 'ribbon_flip_up_260_32'],
  ['ribbonFlipUp(260,60,2000)', 'ribbon_flip_up_260_60'],
  ['ribbonFlipDown(260,28,1000)', 'ribbon_flip_down'],
  ['tangledAfterCross(280,14,2000)', 'tangled_after_cross'],
]);

function resolve(call: string): number[] {
  const name = PINNED.get(call);
  if (name === undefined) {
    throw new Error(
      `${call} is not a pinned golden series. Add it to apps/web/scripts/generate-fixtures.ts, ` +
        `regenerate with \`pnpm --filter @trade-for-life/web fixtures:generate\`, then map it here. ` +
        `Pinned calls: ${[...PINNED.keys()].join(', ')}`,
    );
  }
  // Copied so a test mutating the array cannot corrupt the shared golden for later tests.
  return [...closesOf(name)];
}

/**
 * Expands closes into closed candles. Delegates to the fixtures package so the TypeScript
 * and Go suites derive candles from closes identically — a difference here would show up as
 * a trend-vector mismatch with no obvious cause.
 */
export function makeCandles(closes: readonly number[], stepMs = HOUR): Candle[] {
  return makeGoldenCandles(closes, stepMs);
}

/** The golden series names, for tests that want to iterate the whole corpus. */
export const goldenSeriesNames: string[] = Object.keys(goldenSeries).sort();

export function flatCloses(length: number, value = 100): number[] {
  return resolve(`flatCloses(${length},${value})`);
}

export function monotonicUp(length: number, start = 100, step = 1): number[] {
  return resolve(`monotonicUp(${length},${start},${step})`);
}

export function monotonicDown(length: number, start = 2_000, step = 1): number[] {
  return resolve(`monotonicDown(${length},${start},${step})`);
}

export function downThenUp(downLength: number, upLength: number, start = 200): number[] {
  return resolve(`downThenUp(${downLength},${upLength},${start})`);
}

export function upThenDown(upLength: number, downLength: number, start = 100): number[] {
  return resolve(`upThenDown(${upLength},${downLength},${start})`);
}

export function ribbonFlipUp(downLength = 260, upLength = 28, start = 2_000): number[] {
  return resolve(`ribbonFlipUp(${downLength},${upLength},${start})`);
}

export function ribbonFlipDown(upLength = 260, downLength = 28, start = 1_000): number[] {
  return resolve(`ribbonFlipDown(${upLength},${downLength},${start})`);
}

export function tangledAfterCross(downLength = 280, bounceLength = 14, start = 2_000): number[] {
  return resolve(`tangledAfterCross(${downLength},${bounceLength},${start})`);
}
