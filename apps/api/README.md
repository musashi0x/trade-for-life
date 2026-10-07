# trade-for-life API

Go service backing the scanner: market-data ingestion, server-side scanning, alert
evaluation, Telegram delivery, paper trading, and the authenticated HTTP API.

## Binaries

| Command                    | Role                                                                       |
| -------------------------- | -------------------------------------------------------------------------- |
| `cmd/api`                  | HTTP API. Stateless, scales horizontally.                                  |
| `cmd/worker`               | Ingestion, scan loop, alert evaluation, crossover detection, paper order matching. **Single instance by design.** |
| `cmd/telegram-dispatcher`  | Telegram bot link flow and alert delivery. **Single instance by design.**  |
| `cmd/migrate`              | Applies migrations. Run as an explicit deploy step, never at API startup.  |

The worker is single-instance because it holds the Binance WebSocket connections and owns
the shared request-weight budget. Binance limits are per-IP, so a second worker would
double upstream load against one budget.

The dispatcher is single-instance for a similar reason: it long-polls the bot's updates,
which Telegram serves to one consumer at a time, and its outbound rate limit is
process-local. With `TELEGRAM_ENABLED=false` or no bot token it logs `telegram.disabled`
and exits 0.

Migration is a separate command for the mirror-image reason: API replicas scale
horizontally, and several of them racing to migrate the same database on deploy is a
failure mode worth not having at all.

## Local development

Postgres and Redis come from the compose file at the repository root. Its ports are
deliberately non-default so they never collide with an instance already running locally.

```bash
docker compose up -d
```

```bash
export DATABASE_URL='postgres://tfl:tfl@localhost:55432/tfl?sslmode=disable'
export REDIS_URL='redis://localhost:56379'
go run ./cmd/migrate
go run ./cmd/api
```

Probe it with `curl localhost:8080/livez` and `curl localhost:8080/readyz`. Stopping the
Redis container is the quickest way to see readiness degrade while liveness stays up.

`.env.example` holds a working local configuration with every optional feature off. Copy it
to `.env`; `pnpm dev` at the repository root sources it before starting the API. The Go
binaries do not read `.env` themselves, so export it first when running one directly:

```bash
set -a && . ./.env && set +a
go run ./cmd/worker               # ingestion, scans, crossover detection, paper matching
go run ./cmd/telegram-dispatcher  # only with TELEGRAM_ENABLED=true and a bot token
```

| Variable                      | Required | Default       | Notes                                        |
| ----------------------------- | -------- | ------------- | -------------------------------------------- |
| `DATABASE_URL`                | yes      | —             | Postgres connection string.                  |
| `REDIS_URL`                   | yes      | —             | Redis connection string.                     |
| `PORT`                        | no       | `8080`        | Injected by the platform.                    |
| `LOG_LEVEL`                   | no       | `info`        | `debug`, `info`, `warn`, `error`.            |
| `APP_ENV`                     | no       | `development` | `development` or `production`.               |
| `PUBLIC_RATE_LIMIT_PER_MINUTE`| no       | `600`         | Sustained public request rate per address.   |
| `PUBLIC_RATE_LIMIT_BURST`     | no       | `120`         | Burst capacity per address.                  |
| `WEB_ORIGINS`                 | no       | —             | Comma-separated exact origins allowed in a browser. Empty refuses all cross-origin requests. |
| `CLERK_SECRET_KEY`            | in prod  | —             | Authenticates the API to Clerk when fetching the JWKS. Empty leaves the account endpoints unmounted. |
| `CLERK_AUTHORIZED_PARTIES`    | in prod  | —             | Comma-separated `azp` allowlist. Without it a token minted for another Clerk application is accepted. |
| `REQUIRE_AUTH`                | no       | per `APP_ENV` | Whether market data and the screener also need a verified session. Unset is `false` in development and `true` in production; an explicit `false` in production refuses to start. `true` requires `CLERK_SECRET_KEY`. |
| `ACCOUNT_RATE_LIMIT_PER_MINUTE`| no      | `120`         | Sustained authenticated request rate per account.                                            |
| `ACCOUNT_RATE_LIMIT_BURST`    | no       | `40`          | Burst capacity per account.                                                                  |
| `ALERT_RETENTION_DAYS`        | no       | `30`          | How long a raised alert stays in history before the sweep deletes it.                        |
| `WATCHLIST_RETENTION`         | no       | —             | How long a watchlist row stays before the sweep deletes it, as a Go duration (`168h`). Unset means rows never expire. |
| `WATCHLIST_RETENTION_DRY_RUN` | no       | `false`       | Count what a watchlist sweep would delete without deleting it.                               |
| `TELEGRAM_ENABLED`            | no       | `false`       | Telegram feature flag. Off, the link endpoints answer `503` and the dispatcher exits.        |
| `TELEGRAM_BOT_TOKEN`          | no       | —             | Bot API token from BotFather. Empty means Telegram is disabled. Never commit it.             |
| `TELEGRAM_BOT_USERNAME`       | no       | —             | The bot's handle without the `@`, used to build the deep link.                               |
| `TELEGRAM_DISPATCH_RATE_PER_SEC`| no     | `25`          | Process-local ceiling on outbound messages, kept below Telegram's 30/s global limit.         |
| `CROSSOVER_ENABLED`           | no       | `false`       | Worker only. Runs the EMA7×EMA25 cross+confirm detector that feeds Telegram.                 |
| `SIGNALS_ENABLED`             | no       | `false`       | Off, `/v1/signals` is not mounted and the worker records nothing. The worker needs `CROSSOVER_ENABLED` too. |
| `SIGNALS_RETENTION`           | no       | `720h`        | Worker only. How long a recorded signal is kept, as a Go duration (minimum `24h`).          |
| `NEWS_ENABLED`                | no       | `false`       | Off, `/v1/news` is not mounted and the worker polls no news source.                          |
| `NEWS_SOURCES`                | no       | all five      | Worker only. Comma list of `binance`, `decrypt`, `bitcoinmagazine`, `coindesk`, `cointelegraph`. |
| `NEWS_POLL_INTERVAL`          | no       | `5m`          | Worker only. How often the sources are polled, as a Go duration (minimum `1m`).              |
| `NEWS_RETENTION`              | no       | `720h`        | Worker only. Items published longer ago are skipped and pruned (minimum `24h`).              |
| `PAPER_TRADING_ENABLED`       | no       | `false`       | Off, `/v1/paper` is not mounted and the worker runs neither the price feed nor the matcher. (`MARKET_STREAM_ENABLED` also starts the price feed, never the matcher.) |
| `PAPER_STARTING_BALANCE`      | no       | `10000`       | USDT balance of a new or reset paper account. Must be above zero.                            |
| `PAPER_MAKER_FEE`             | no       | `0.001`       | Maker fee as a fraction, so 0.1% is `0.001`. At most `0.05`.                                  |
| `PAPER_TAKER_FEE`             | no       | `0.001`       | Taker fee as a fraction. At most `0.05`.                                                     |
| `PAPER_SLIPPAGE_BPS`          | no       | `5`           | Slippage on taker fills (market orders, limits that cross on placement, and stops that trigger into a marketable limit), in basis points (0–1000). |
| `PAPER_PRICE_STALE_AFTER`     | no       | `10s`         | How old a sampled price may be before an order refuses it, as a Go duration.                 |
| `PAPER_MAX_OPEN_ORDERS`       | no       | `50`          | Open orders allowed per paper account. Each OCO leg counts as one.                           |
| `PAPER_TOPUP_MAX`             | no       | `100000`      | Most one virtual top-up may add, in USDT. Must not exceed `PAPER_BALANCE_CAP`.               |
| `PAPER_BALANCE_CAP`           | no       | `1000000`     | Ceiling on starting balance plus top-ups since the last reset, in USDT. Must exceed `PAPER_STARTING_BALANCE`. |
| `MARKET_STREAM_ENABLED`       | no       | `false`       | Off, `/v1/market/stream` is not mounted (`404`) and the worker opens no focus connection. Also starts the price feed behind the 24h ticker. |
| `MARKET_STREAM_MAX_SYMBOLS`   | no       | `25`          | Worker only. Symbols focused at once, 1–100; each costs seven streams on one Binance connection. |
| `MARKET_STREAM_MAX_PER_CALLER`| no       | `4`           | API only. Concurrent streams per signed-in account, or per address when anonymous. Over the cap is `429`. |
| `MARKET_STREAM_MAX_STREAMS`   | no       | `1000`        | API only. Concurrent streams per replica. Both caps are per process, so they scale with the replica count. |

A Telegram message reaches a user only when both `TELEGRAM_ENABLED` and `CROSSOVER_ENABLED`
are on: the first gates the consumer, the second the producer. Running the producer alone is
how a rollout checks the detection rate before anyone is messaged. The paper and market
stream settings are validated even while their flags are off, so a bad value fails the deploy
rather than the day the flag is flipped.

Missing or invalid variables are all reported together at startup, so a misconfigured
deployment fails once with a complete message rather than one variable at a time.

## HTTP surface

Every resource endpoint sits under `/v1`. The probes do not: they are platform contracts,
not client ones, and must not move when the API version does.

| Endpoint                                | Auth   | Notes                                                         |
| --------------------------------------- | ------ | ------------------------------------------------------------- |
| `GET /livez`                            | none   | Succeeds whenever the process can serve HTTP.                 |
| `GET /readyz`                           | none   | `503` naming the dependency when Postgres or Redis is down.   |
| `GET /v1`                               | none   | Service name, build version, and API version.                 |
| `POST /v1/client-errors`                | none   | Browser error reports, logged as client-originated. `202`. Never needs a session, even under `REQUIRE_AUTH`. |
| `GET /v1/universe`                      | public | Stored universe snapshot. `minQuoteVolume`, `limit`.          |
| `GET /v1/klines?symbol=&timeframe=`     | public | Closed candles, cache-first. Ineligible symbol is `404`.      |
| `GET /v1/klines/batch?timeframe=&symbol=…` | public | Up to 50 series of one timeframe. Per-symbol failures are items in a `200`. |
| `GET /v1/status`                        | public | Weight budget, backoff state, degraded subsystems.            |
| `GET /v1/market/stream?symbol=&interval=` | public | SSE: snapshot, then live book, trades, forming candle, 24h ticker and `stale`/`live` status for one symbol. Bad symbol or interval is `400`, over a stream cap `429`, flag off `404`. |
| `GET /v1/scan?timeframes=`              | public | The shared screener. `timeframes` filters the stored rows and never triggers a rescan. |
| `GET/PUT /v1/watchlist`                 | Clerk  | The caller's own watchlist. `PUT` replaces the whole list.    |
| `PUT/DELETE /v1/watchlist/:symbol`      | Clerk  | Add or remove one symbol. Full list answers `409`.            |
| `GET/PUT /v1/settings`                  | Clerk  | The caller's own scanner settings, validated on write.        |
| `GET /v1/alerts?limit=&cursor=`         | Clerk  | The caller's own alert history, newest first. `includeSuppressed=true` adds the ones held back. |
| `GET /v1/alerts/unread`                 | Clerk  | The caller's unread count on its own.                         |
| `POST /v1/alerts/read`                  | Clerk  | Marks `{"ids":[…]}` or `{"all":true}` read. One is required.  |
| `POST /v1/alerts/:id/read`              | Clerk  | Marks one alert read. Not the caller's is `404`.              |
| `POST/DELETE /v1/telegram/link`         | Clerk  | Mint a one-time deep link to the bot, or revoke the link.     |
| `GET /v1/telegram/status`               | Clerk  | Link state with a masked chat id, opt-out and direction counts. |
| `PUT /v1/telegram/opt-out`              | Clerk  | Replace the muted-symbol list (at most 500). Kept, but no longer read by the dispatcher. |
| `PUT /v1/watchlist/:symbol/telegram-direction` | Clerk | Set one watchlist row's alert direction.               |
| `GET /v1/paper/account`                 | Clerk  | Balances and equity marked to the latest prices.              |
| `POST /v1/paper/account/reset`          | Clerk  | Back to the starting balance. Starts a new epoch; history is kept. |
| `POST /v1/paper/account/deposit`        | Clerk  | Add capped virtual USDT; never counted as profit. `201`, or `200` when `clientRef` replays an earlier deposit. |
| `POST /v1/paper/orders`                 | Clerk  | Place a `MARKET`, `LIMIT`, `LIMIT_MAKER`, `STOP_LOSS_LIMIT` or `TAKE_PROFIT_LIMIT` order; stops take `stopPrice` and/or `trailingDelta`. `201`, or `200` when `clientOrderId` replays an earlier one. |
| `GET /v1/paper/orders?status=&limit=&cursor=` | Clerk | The current epoch's orders, newest first. `status` is `open` or `all`. |
| `DELETE /v1/paper/orders/:id`           | Clerk  | Cancel one open order. Already filled or cancelled is `409`. Cancelling an OCO leg cancels the whole list. |
| `POST /v1/paper/orderList/oco`          | Clerk  | Place an OCO list (legacy body: `price` limit leg, `stopPrice` and `stopLimitPrice` stop leg). `201`, or `200` when `listClientOrderId` replays an earlier one. |
| `DELETE /v1/paper/orderList/:id`        | Clerk  | Cancel both legs of an OCO list. Already done is `409`.       |
| `GET /v1/paper/rules/:symbol`           | Clerk  | Tick and step size, quantity and notional limits, trailing bounds, OCO and trailing permissions, fee rates. Cached privately for an hour. |
| `GET /v1/paper/fills?limit=&cursor=`    | Clerk  | The current epoch's fills, newest first.                      |
| `GET /v1/paper/activity?after=&limit=`  | Clerk  | Change feed in ascending order; the returned cursor is the next `after`. |
| `GET /v1/paper/equity?from=&to=`        | Clerk  | Equity snapshots, oldest first. RFC 3339 bounds; defaults to the last seven days. |

"Public" means no session is needed while `REQUIRE_AUTH` is off, which is the development
default. With it on, as it always is in production, those endpoints need a verified session
too. The Telegram endpoints answer `503` while `TELEGRAM_ENABLED` is off, the paper
endpoints are not mounted at all while `PAPER_TRADING_ENABLED` is off, and the market stream
route is not mounted while `MARKET_STREAM_ENABLED` is off.

The public endpoints carry a per-address token bucket. It is per-process rather than shared
through Redis: the limiter sits on the hot path of the endpoints that must keep serving when
Redis is down, and it bounds abuse rather than metering a quota — the hard ceiling on
upstream load is the shared weight budget, which is genuinely shared. Rejections answer
`429` with `Retry-After` and do not execute the requested work.

The sustained rate is sized from a real cold start rather than picked round: one scanning
tab issues a request per symbol per timeframe, about 2000 for the full universe, and the
browser-side path this replaced could manage roughly 450 a minute against Binance's own
budget. Setting the limit below that would make the move to this API a visible regression.

Browsers are additionally gated by `WEB_ORIGINS`. It is an exact-match list; `*` is rejected
at load rather than accepted, because a wildcard cannot be combined with credentials and
would otherwise produce a configuration that looks permissive and then fails in the browser
the moment a session token is attached.

`/v1/klines` will only spend upstream weight on a symbol that is in the stored universe, so
an arbitrary request parameter cannot be turned into a Binance request. Concurrent misses
for the same series collapse into one upstream call.

`/v1/klines/batch` answers the same question for many symbols at once, which is how a scan
sweep reads the universe in a few dozen requests rather than one per series. Symbols are
repeated `symbol` parameters — not a comma-separated list, since a comma is a legal symbol
character — de-duplicated, at most 50 per request, all for one `timeframe`. Hits come from
one Redis `MGET`; misses are checked against the universe in one query and fetched through
the same collapsed path as `/v1/klines`, at most four at a time. The response lists every
requested symbol exactly once, in `series` or in `errors`:

```json
{
  "timeframe": "1h",
  "series": [{ "symbol": "BTCUSDT", "candles": [], "cached": true }],
  "errors": [{ "symbol": "ZZZUSDT", "code": "not_found", "message": "unknown or ineligible symbol" }]
}
```

An ineligible symbol is a `not_found` item and an upstream failure a `service_unavailable`
item (with `details.retry_after_seconds` when upstream named one); neither fails the other
series. A malformed request — no symbols, more than 50, a bad timeframe or symbol — is
still a `400`. The per-address limit charges a batch one token per ten distinct symbols,
so batching cuts request count without widening what one address may read. The response
is gzipped when the client accepts it.

### Authentication

Identity comes from a verified Clerk session token and from nowhere else. The owner key is
`claims.Subject`; no endpoint accepts an account identifier in a body, a query parameter, or
a header. That is the difference between "my watchlist" and "any watchlist I can name".

Tokens are additionally checked against `CLERK_AUTHORIZED_PARTIES`. A token minted for
another Clerk application is a perfectly valid token — it is simply not for this API — so
without the allowlist it would be accepted here.

Every rejection answers `401` with the same message whatever went wrong: distinguishing
"expired" from "wrong party" from "malformed" tells a caller probing the API which of their
guesses was closer. The detail goes to the logs under the request id instead.

The middleware wraps Clerk's `WithHeaderAuthorization` rather than
`RequireHeaderAuthorization`. The latter answers a bare `403` with an empty body when the
token is missing, which escapes the uniform error envelope; enforcing the claims in Echo
keeps one response shape across every rejection reason.

Without `CLERK_SECRET_KEY` the account endpoints are not mounted at all. Mounting them with
no way to verify a token would answer `401` to a correct request, which reads as a bug in
the client rather than as a misconfigured server.

### Alert history

History is paginated with an opaque cursor over `(fired_at, id)` — the sort key itself.
`fired_at` alone is not unique, because one transaction raising several alerts stamps them
all with the same `NOW()`, so the identifier is the tie-break that makes the order total.

It is deliberately not the `seq` column. `seq` is assigned before commit, so its ordering is
only trustworthy while a single writer holds it; that promise is spent on the event stream,
whose cursor moves forward and never looks back. History can always be re-read from the top,
so it does not borrow the same guarantee and does not become a second thing to fix if alert
writing is ever sharded.

Suppressed alerts — the ones a cooldown or a mute held back — are excluded by default and
never counted as unread. Putting them in the feed later would deliver exactly what those
existed to withhold. `includeSuppressed=true` serves the full record for the question the
column exists to answer: did something fire and get held back.

Alerts are kept for `ALERT_RETENTION_DAYS`, thirty by default. The number comes from what the
feed is for rather than from what storage costs: the feed answers "what did I miss", and a
confirmation from two months ago describes a market that has since moved. Thirty days still
covers a month away from the app and about thirty closes of the slowest timeframe scanned. A
rolling window rather than a per-account cap, because a cap truncates a busy month for one
account and leaves a quiet year for another.

The sweep runs in the API process on an hourly ticker, not in the worker: the API is the
process that is always up, and the sweep is an idempotent batched `DELETE` that does not need
the worker's exclusivity. Replicas coordinate through a transaction-scoped advisory lock, so
only one sweeps at a time and one dying mid-pass releases it. **If the sweep never runs,
nothing is lost and nothing breaks** — history is still served correctly and every endpoint
still works; the `alerts` table simply grows without bound until reads slow and the disk
fills. That is why a failed pass is a warning rather than an error, and why the next tick just
tries again.

### Watchlist retention

Watchlist rows expire `WATCHLIST_RETENTION` after they were added, and the recommended
production value is `168h` — seven days. It is **unset by default, and unset means no expiry**:
these are rows a user added by hand, so an upgrade must not start deleting them. Setting the
variable is the feature flag, which is why there is no separate boolean to keep consistent
with it, and why a typo fails towards deleting nothing.

The window is per row, measured from that row's `created_at`. A symbol added today survives a
sweep that removes one added eight days ago. **Re-adding a symbol is how a user keeps it**:
the insert is `ON CONFLICT DO UPDATE SET created_at = NOW()`, so the add stays a no-op for the
list's content and ordering while moving the clock.

Only watchlist rows are deleted. The per-symbol Telegram direction in
`telegram_watchlist_direction` deliberately survives, because a re-added symbol is specified to
come back with the direction the user last chose — expiry behaves exactly like the user
removing the symbol, not like the account being erased.

The sweep runs in the API on an hourly ticker beside the alert sweep, in bounded batches under
its own transaction-scoped advisory lock, for the same reasons. Its summary line is logged on
every pass, including one that deleted nothing, so a sweep that is running with nothing to do
can be told apart from one that was never constructed; `swept=false` on that line means another
replica held the lock, not that the table was empty. A swept row stops costing a kline
subscription on the worker's next reconcile, with no extra wiring.

Before enabling it against real data, set `WATCHLIST_RETENTION_DRY_RUN=true` alongside the
window. The sweep then counts what it would delete and deletes nothing, which is how the blast
radius of a first pass is known before anything is removed. Rolling back is unsetting
`WATCHLIST_RETENTION`; rows already deleted are recoverable only from a database restore.

### Degraded modes

Two subsystems keep serving when Redis is unreachable rather than failing:

| Subsystem       | Reduced behaviour                                              |
| --------------- | -------------------------------------------------------------- |
| `weight_budget` | Falls back to a per-process rolling window.                    |
| `kline_cache`   | Reports every read as a miss; series are fetched upstream.      |

Both are named on `/readyz` under `degraded` (status `degraded`, still `200`) and on
`/v1/status`. Neither fails readiness: pulling a serving process out of rotation for a
condition it was built to absorb would turn a degradation into an outage.

With paper trading on, `/readyz` also names `price_feed` when no sampled price is newer than
`PAPER_PRICE_STALE_AFTER`, which is how an API replica tells that the worker's feed is down;
an unreadable price store counts as stale. It does not fail readiness either. While it lasts,
new paper orders, limits included, are refused with `409 PAPER_PRICE_UNAVAILABLE`, because the
sampled price is what fixes the line a resting order may fill across. Account reads keep
serving balances and flag equity as stale instead of failing.

## Regenerating database code

```bash
sqlc generate
```

Generated code lands in `internal/store/dbgen` and is never hand-edited.

## Logging conventions

Everything below is enforced or verified somewhere — by `internal/logging`, by a test, or
by review. They are conventions because breaking them degrades the logs silently rather
than loudly.

### Structure

Single-line JSON to stdout. Nothing writes to files; the platform captures stdout and
parses JSON into queryable attributes. Every line carries `time`, `level`, `msg`, and
`service`.

### Levels

`error` means **a human needs to look at this**. Nothing else.

This is the rule most easily eroded, and eroding it costs the most: querying `@level:error`
is only a usable alerting signal while the result set over a normal day is small enough to
read. Conditions the system is designed to handle are warnings:

| Condition                                  | Level   |
| ------------------------------------------ | ------- |
| Binance responds `429`/`418`, backoff runs | `warn`  |
| WebSocket drops and reconnects             | `warn`  |
| Readiness probe fails                      | `warn`  |
| Client sends an invalid request            | `debug` |
| Handler panics                             | `error` |
| Write fails after its retries              | `error` |

A `4xx` is not an error. It is the API working.

### Numbers are numbers

Measured quantities are emitted as JSON numbers, never formatted into the message:

```go
logger.Info("cycle complete", slog.Int("scan_duration_ms", 4231))  // filterable by range
logger.Info(fmt.Sprintf("cycle took %dms", 4231))                  // not filterable at all
```

The platform's numeric filters (`@scan_duration_ms:>5000`) only work on numbers. This is
what makes cycle summaries serve as the metrics surface instead of a metrics stack.

### Volume

Never one line per symbol per cycle at the default level. A few hundred symbols per cycle
would bury everything else and outrun retention within hours.

- Cycles emit a **summary**: a small constant number of lines.
- Per-symbol detail is `debug` level, or `error`-level when that symbol fails.
- Repeated identical failures carry an occurrence count rather than one line each.

Every fetch cycle — a universe refresh, a reconnect backfill — emits one `fetch cycle
complete` line carrying `weight_consumed`, `weight_ceiling`, `symbols_errored`, and
`duration_ms` as JSON numbers, plus a `cycle` label naming which kind it was. That is what
makes rate-limit headroom queryable: `@cycle:universe @weight_consumed:>500`.

Coalescing is `internal/logging.Throttle`. The first occurrence of a failure always reports
immediately; repeats inside the interval are counted and land on the next emitted line as
`occurrences`, with `streak_ms` giving the streak's age. Recovery resets the streak, so a
flap an hour later reports as new rather than as a continuation.

### Correlation

Two identifiers span the async boundary between the API and the worker:

- `request_id` — per HTTP request. Generated, or adopted from an inbound `X-Request-Id`
  when that value is safe to log. Returned in the error envelope's `details` on `5xx`, so a
  user can quote something that finds the server-side line.
- `cycle_id` — per scan cycle. Stamped on every line the cycle emits and persisted on each
  alert row, so "why did this alert fire" resolves to that cycle's logs.

An inbound request identifier is attacker-controlled. It is bounded in length and
restricted to unreserved characters before being adopted; anything else is replaced with a
generated one. Without that, a newline in the header forges log lines.

### Secrets

Redaction lives in the handler, not at call sites. An attribute under a sensitive key —
`authorization`, `token`, `cookie`, `password`, `secret`, and the rest of the list in
`internal/logging` — is replaced with `[redacted]` regardless of what the call site
intended. Connection-string keys keep their scheme and host and lose everything else, so a
line can still say which dependency failed without saying with what password.

Relying on every future call site to remember to sanitise is not a control. `logging_test.go`
asserts that a bearer token logged under any sensitive key never reaches the output.

Clerk user identifiers **are** logged, deliberately. They are opaque and are what makes a
support question answerable.

### Logs are not the record

Platform log retention is finite. The `alerts` table is the durable record of what fired.
Nothing should ever need to search the logs to answer "did this user get their alert".

## Scan cadence

Measured over the live 409-symbol universe rather than estimated:

| Cycle        | Duration   | Weight |
| ------------ | ---------- | ------ |
| Cold start   | 222,461 ms | 3,414  |
| Steady state | 3,789 ms   | 390    |

A steady-state cycle uses about 6% of its 60-second interval and 43% of the 900 weight
ceiling, because the cache only refetches a series whose candle has actually closed. That
answers the design's open question about per-timeframe cadence: **no staggering is needed**,
and adding it would be scheduling complexity solving a problem the measurements say does not
exist. Worth revisiting if the universe or the timeframe set grows substantially.

The cold-start figure is what a restart costs before the cache is warm, not what the system
does per minute.
