# @trade-for-life/fixtures

Golden vectors for the indicator and scan pipeline. The TypeScript suite in `apps/web` and
the Go suite in `apps/api` both assert against the JSON in `vectors/`. If either
implementation stops agreeing with these files, CI fails.

Two layers are covered: the indicators (`ema`, `trend`, `cross`, `mtf`) and the
screener-row assembly built on top of them (`screener`).

## The rule: generate once, then freeze

These files are **generated**, not hand-authored, and once committed they are treated as
the specification of the algorithm rather than as output.

That means the order of operations for any intentional behavior change is:

1. Change the fixtures first — regenerate, and review the diff line by line.
2. Change both implementations to satisfy the new fixtures.

Regenerating to make a failing test pass is backwards, and defeats the only mechanism that
keeps the two implementations honest. A fixture diff in a pull request is a claim that the
algorithm's behavior changed on purpose, and should be read that way.

CI enforces the half of this it can. The `parity` job runs the vectors through both
languages and then regenerates them: if regeneration produces a diff, the goldens are stale
relative to the implementation and the build fails. That catches "changed the code, forgot
the fixtures". It cannot catch "regenerated to make a failing test go green" — that one is
a review responsibility, which is why a fixture diff deserves a second look.

## Who asserts against these

| Suite                                            | Runs                             |
| ------------------------------------------------ | -------------------------------- |
| `apps/web/src/lib/indicators/goldens.test.ts`     | Vitest, via the loader in `src/`  |
| `apps/api/internal/indicators/goldens_test.go`    | `go test -run TestGolden`         |
| `apps/web/src/lib/scanner/goldens.test.ts`        | Vitest, via the loader in `src/`  |
| `apps/api/internal/scanner/goldens_test.go`       | `go test -run TestGolden`         |

The Go decoder has one extra obligation the TypeScript side does not — see the non-finite
section below.

## Why generated rather than hand-written

`apps/web/src/lib/indicators/fixtures.ts` holds procedural *generators* — `monotonicUp`,
`ribbonFlipUp`, `tangledAfterCross` — not literal vectors, and the expected values live as
hand-computed inline assertions in `ema.test.ts`, `trend.test.ts`, and `mtf.test.ts`. There
was nothing to extract, so the generator script materializes each named series, runs it
through the TypeScript implementation, and writes inputs and outputs here.

This is a **parity mechanism, not a correctness proof**. What makes it sound rather than
circular is that the hand-computed assertions in the existing test files stay untouched and
continue to validate the implementation these goldens are generated from. The goldens
inherit that verification and carry it across the language boundary.

## Regenerating

```bash
pnpm --filter @trade-for-life/web fixtures:generate
```

The script lives in `apps/web` because it needs the indicator implementation. Putting it
here would make this package depend on the web app and invert the dependency direction.

## File shapes

All four vector files are plain JSON with no comments, readable by `encoding/json` and
`JSON.parse` alike. The TypeScript types are exported from `src/index.ts`.

### `series.json`

A map of series name to `{ description, stepMs, closes }`. The closes are the raw input;
`stepMs` is the candle spacing used to expand them.

Both suites must expand closes to candles identically or the trend vectors will not
reproduce. The canonical expansion is `makeCandles` in `src/index.ts`: `openTime` is
`index * stepMs`, `open` is the previous close (the first candle opens at its own close),
`high` is `max(open, close) * 1.001`, `low` is `min(open, close) * 0.999`, `volume` is
always `1000`, and `closeTime` is `openTime + stepMs - 1`.

### `ema.json`

An array of cases. Each has either a `series` name or inline `closes` — never both — plus
the `period`, the `insufficientData` flag, and `values` index-aligned with the input.

`values` uses `null` where the average has not yet seeded. The TypeScript implementation
represents that as `undefined`; the Go implementation should map it to whatever its own
"not yet defined" representation is. Do not collapse the two — an off-by-one in the seed
index is exactly the kind of divergence these vectors exist to catch.

### `trend.json`

An array of cases: a `series` name, the `timeframe`, the `config` passed to
`classifyTrend`, and the complete expected `TimeframeAnalysis`.

The full analysis is stored rather than a summary, because the fields that drift between
implementations under a subtle change — `candlesSinceAlignment`, `alignedSinceCloseTime`,
`saturated`, `crossedOnLastCandle` — are precisely the ones a summary would omit.

### `cross.json`

An array of `findLastCross` cases: a `series` name, the `fastPeriod` and `slowPeriod` of
the trigger pair, and the expected `CrossInfo` or `null`.

These are separate from `trend.json` because the series they cover are around a hundred
candles — far below the classification floor — so running them through `classifyTrend`
would only ever produce an insufficient-history `NEUTRAL` and test nothing about crosses.

### `mtf.json`

An array of cases: fully materialized input `analyses`, the `settings`, and the expected
`MtfConfirmation` or `null`.

Analyses are stored materialized rather than as series references so that `evaluateMtf` can
be tested as the pure function it is, without either suite recomputing indicators first.

### `screener.json`

An object with two arrays, covering the row assembly rather than the indicators.

`rows` are `buildScanResult` cases: the call's arguments plus an `expected` block holding
only the derived fields — `formingTimeframes`, `freshestCandlesSinceAlignment`,
`hasFormingTimeframe`, `allInsufficientHistory`. The rest of a row is a copy of `info`, and
asserting on a copy would report a divergence in the wrong place.

`sorts` are `sortResults` cases: a `key`, the rows as `buildScanResult` inputs, and the
resulting symbol order. Rows are stored as inputs rather than as assembled rows so a change
to the assembly cannot quietly rewrite what the sort is handed.

The entries worth the file space are the exhausted ties — equal freshness *and* equal
volume, equal volume under the volume key — where both implementations must fall back to
input order. A comparator that is merely close enough reshuffles a user's screener
depending on which side rendered it, and neither language's own assertions would notice.

Analyses are stored fully materialized here for the same reason as in `mtf.json`. Cases
where every timeframe lacks history carry `emaDistance` as the `"Infinity"` sentinel, so
this file is also what exercises the non-finite path end to end.

### `meta.json`

Provenance: what the vectors were generated from and how many of each kind exist, so a
stale or partially regenerated set is recognisable.

The screener counts sit in a `screener` key beside `counts` rather than inside it, because
the indicator suites assert on `counts` exactly.

## Floating-point equality

Values are written at full `JSON.stringify` precision, which round-trips IEEE-754 doubles
exactly. Go's `encoding/json` decodes them into `float64` without loss.

Compare with a tolerance rather than exact equality — the existing TypeScript tests use
`1e-8`, and Go should match. Identical arithmetic in a different order can still differ in
the last bits, and a parity check that fails on that is noise rather than signal.

## Non-finite numbers are sentinel strings

`Infinity`, `-Infinity`, and `NaN` are stored as the JSON **strings** `"Infinity"`,
`"-Infinity"`, and `"NaN"`, not as numbers.

This is not cosmetic. `JSON.stringify` renders all three as `null`, and Go's
`encoding/json` decodes `null` into a `float64` as a silent `0`. A vector would then assert
nothing, and an implementation returning zero where the reference returns infinity would
pass. `emaDistance` is `Infinity` on every insufficient-history case, so real vectors
depend on this.

The Go decoder must therefore handle these fields as `json.Number`-or-string rather than
binding them straight to `float64`. The TypeScript loader does it with a `JSON.parse`
reviver in `src/index.ts`.

One caveat, noted because it is invisible otherwise: a genuine string field whose value is
exactly `"Infinity"`, `"-Infinity"`, or `"NaN"` would be converted to a number on load. No
field in these vectors carries such a value, and series descriptions should avoid it.
