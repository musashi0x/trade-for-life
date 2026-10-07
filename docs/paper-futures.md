# Paper futures

Simulated Binance USDⓈ-M perpetuals: isolated margin, one-way mode, priced from live futures data, funded by transfers from the spot paper account. Nothing is ever sent to an exchange, and no API key is used. Design and spec: OpenSpec change `paper-futures-trading`.

## What the user sees

`/paper/futures?symbol=BTCUSDT` (linked from the spot page when the feature is on):

- **Header:** last, mark and index price; the funding rate; a countdown to the next settlement.
- **Order form:**
  - leverage, up to the symbol's bracket maximum, locked while the symbol has a position or open orders;
  - Market, Limit, Stop Market and Take Profit Market, with reduce-only, close-position, and last or mark price as the stop trigger;
  - an estimated margin cost.
- **Tabs:**
  - positions, with server-computed uPnL, ROE and liquidation price, plus Close and Margin actions;
  - open orders, order history, trade history, and transactions (income).
- **Transfer dialog:** moves USDT between the spot account and the futures wallet. The futures wallet starts empty.

A transfer is never profit or loss on either side, and never counts toward the top-up cap. A spot reset also empties the futures wallet, closes its positions and cancels its orders. The two wallets share an epoch, so reset-then-transfer cannot create money.

## How it works

```
fstream /market/stream (!markPrice@arr@1s + !miniTicker@arr)
   │  worker: futuresPipeline ──▶ Redis tfl:fpx (mark|index|rate|nextFundingT|E), tfl:flast, tfl:fpx:last
   │                       └──▶ paperfuturesmatch.Matcher (index of open orders and positions)
   │                               fills · stop triggers · liquidations · funding ──▶ PaperFuturesStore
fapi exchangeInfo (hourly) ──▶ futures_symbols            (re-checks under spot-then-futures locks)
www.binance.com brackets (daily) ──▶ futures_symbols.brackets
API /v1/paper/futures/* ◀── Clerk ── web /paper/futures
API /v1/futures/premiumIndex (public, Redis only)
```

- **Market data path.** Streams come from `wss://fstream.binance.com/market/stream`. The legacy `/stream` and `/ws` paths accept a connection and then send nothing. If the feed is silent after a deploy, check this path first.
- **Brackets** come from Binance's public website endpoint, not `/fapi/v1/leverageBracket`, which needs a signature.
  - They are refreshed daily and validated per symbol (contiguous tiers, exact `cum` continuity, non-increasing leverage).
  - Failures keep the last good row.
  - Before the first refresh, the committed snapshot `internal/paperfutures/snapshot.json` applies; past that, a conservative fallback (20× max).
  - Regenerate the snapshot with `go run ./cmd/futuresbrackets` (from `apps/api`).
- **Liquidation**
  - Rule: margin + uPnL(mark) ≤ maintenance margin. It is inclusive and checked on every fresh mark.
  - The worker raises it; the store re-checks it from stored values, then closes the position at its bankruptcy price. The user loses exactly the isolated margin.
  - A stale mark pauses liquidation.
- **Funding**
  - Settles when a symbol's announced `nextFundingTime` passes, using the realized rate and mark from `GET /fapi/v1/fundingRate`. It polls for up to 3 minutes, then falls back to the stream's rate and logs a warning.
  - It charges the size held at T, taken from the fills.
  - It is idempotent per position and funding time; times are normalized to the minute.
  - On worker start it catches up the last 24 hours.

## Configuration

| Variable | Default | Binary | Meaning |
| --- | --- | --- | --- |
| `PAPER_FUTURES_ENABLED` | `false` | both | Mounts the routes and starts the futures feed, matcher and jobs. Refused without `PAPER_TRADING_ENABLED`. |
| `PAPER_FUTURES_MAKER_FEE` | `0.0002` | both | Fraction. |
| `PAPER_FUTURES_TAKER_FEE` | `0.0005` | both | Fraction. |
| `PAPER_FUTURES_DEFAULT_LEVERAGE` | `20` | API | For a symbol the user has not set; clamped to its bracket maximum. |

Shared with spot: `PAPER_SLIPPAGE_BPS`, `PAPER_PRICE_STALE_AFTER`, `PAPER_MAX_OPEN_ORDERS`, `PAPER_STARTING_BALANCE`.

## Rollout

1. Apply migration `00011_paper_futures.sql` with `go run ./cmd/migrate`. It is additive. Its down migration returns any futures money to spot USDT before dropping tables, so run it only to abandon the feature.
2. Deploy the worker, then the API, then the web, all with `PAPER_FUTURES_ENABLED=false`. The web hides the Futures link while `/v1/futures/premiumIndex` answers 404.
3. Turn the flag on in the worker. Check the logs for `futures universe refreshed` (about 525 eligible), `futures brackets refreshed` (`rejected` should be 0), and `futures feed summary` with a small `last_mark_age_ms`. Then check that `tfl:fpx:last` is current.
4. Turn the flag on in the API. Confirm `/readyz` lists `futures_price_feed` as not degraded.
5. Rollback: turn the flag off in the API, then the worker. The data stays.

## Operational queries

```sql
-- Open positions by symbol
SELECT symbol, count(*), sum(isolated_margin) FROM paper_futures_positions
WHERE closed_at IS NULL GROUP BY symbol ORDER BY 2 DESC;

-- Liquidations in the last day
SELECT symbol, count(*), sum(amount) FROM paper_futures_income
WHERE type = 'LIQUIDATION' AND created_at > now() - interval '1 day' GROUP BY symbol;

-- Brackets that never refreshed (running on the snapshot or fallback)
SELECT symbol FROM futures_symbols WHERE eligible AND brackets IS NULL;
```

The worker's `futures matcher summary` line, once a minute, counts:
- fills, triggers, expiries, liquidations;
- settlements, fallback settlements and forgiven funding;
- dropped jobs and unknown bus messages.

## Testing against the local stack

```bash
cd apps/api
go test ./internal/paperfutures/ ./internal/paperfuturesmatch/ ./internal/paperapi/
go test -race -tags=integration ./internal/store/ ./internal/paperfuturesmatch/
```

`TestPaperFuturesEndToEnd` drives one user through transfer, leverage, open, add margin, funding, liquidation and reset. It uses the real handlers, store, Redis price store and matcher, with only Clerk and Binance stubbed.
