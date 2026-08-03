import { describe, expect, it } from 'vitest';
import { meta, screenerVectors } from '@trade-for-life/fixtures';
import {
  buildScanResult,
  hasFormingTimeframe,
  isAllInsufficientHistory,
  sortResults,
} from './results';

/**
 * The TypeScript half of the cross-language parity check for screener-row assembly.
 *
 * `results.test.ts` and its Go counterpart each assert against their own expectations,
 * which leaves the two implementations free to drift: a different `formingTimeframes`
 * order or a different sort tie-break would keep both suites green while reordering a
 * user's screener depending on which side rendered it. The Go suite reads these same
 * vectors, so a divergence fails on both sides at once.
 *
 * The vectors are generated from this implementation and then frozen — regenerating to
 * make a failing test pass defeats the mechanism. See `packages/fixtures/README.md`.
 */

const { rows, sorts } = screenerVectors;

describe('golden screener row vectors', () => {
  it.each(rows.map((v) => [v.name, v] as const))('%s', (_name, vector) => {
    const row = buildScanResult(vector.info, vector.analyses, vector.updatedAt, vector.mtf);

    expect(row.formingTimeframes).toEqual(vector.expected.formingTimeframes);
    expect(row.freshestCandlesSinceAlignment).toBe(vector.expected.freshestCandlesSinceAlignment);
    expect(hasFormingTimeframe(row)).toBe(vector.expected.hasFormingTimeframe);
    expect(isAllInsufficientHistory(vector.analyses)).toBe(vector.expected.allInsufficientHistory);
  });
});

describe('golden screener sort vectors', () => {
  it.each(sorts.map((v) => [v.name, v] as const))('%s', (_name, vector) => {
    const built = vector.rows.map((row) =>
      buildScanResult(row.info, row.analyses, row.updatedAt, row.mtf),
    );

    expect(sortResults(built, vector.key).map((row) => row.symbol)).toEqual(vector.expected);
  });
});

describe('golden screener vector provenance', () => {
  // A silently truncated vector file would make every test above pass while asserting
  // nothing, so the counts recorded at generation time are checked too.
  it('records counts matching the vectors on disk', () => {
    expect(meta.screener).toEqual({ rows: rows.length, sorts: sorts.length });
  });

  it('covers the paths where the two sides could disagree about the row existing at all', () => {
    expect(rows.some((v) => v.expected.allInsufficientHistory)).toBe(true);
    expect(rows.some((v) => !v.expected.hasFormingTimeframe)).toBe(true);
    expect(sorts.some((v) => v.key === 'recency')).toBe(true);
    expect(sorts.some((v) => v.key === 'volume')).toBe(true);
    expect(sorts.some((v) => v.key === 'change')).toBe(true);
  });
});

/**
 * An insufficient-history analysis carries an `emaDistance` of `Infinity`. `JSON.stringify`
 * renders that as `null`, and Go's decoder restores `+Inf` from the same `null` — so both
 * sides put identical bytes on the wire. If the fixture sentinel ever stopped decoding,
 * this would read as the string `"Infinity"` or as `0` and the row's meaning would flip
 * from "unmeasurable" to "touching".
 */
describe('golden screener non-finite handling', () => {
  const insufficient = rows.find((v) => v.expected.allInsufficientHistory);

  it('decodes the sentinel back to Infinity rather than a string', () => {
    expect(insufficient).toBeDefined();
    const analyses = Object.values(insufficient!.analyses);
    expect(analyses.length).toBeGreaterThan(0);
    analyses.forEach((analysis) => {
      expect(analysis!.emaDistance).toBe(Number.POSITIVE_INFINITY);
    });
  });

  it('serializes the assembled row to the null the Go side decodes', () => {
    const row = buildScanResult(
      insufficient!.info,
      insufficient!.analyses,
      insufficient!.updatedAt,
      insufficient!.mtf,
    );

    expect(JSON.stringify(row)).toContain('"emaDistance":null');
  });
});
