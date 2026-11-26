# Trade-for-Life — Agent Instructions

This file is the canonical project guide for AI coding agents (Grok, Claude Code, Codex, Cursor, and others). Prefer it over training-data guesses when project conventions conflict.

## What this product is

**Trade-for-Life** screens the **Binance USDT spot** market for multi-EMA ribbon trends across multiple timeframes, with watchlists, settings, and alerts.

Architecture direction (in progress under OpenSpec change `backend-platform-foundation`):

- **Go API** (`apps/api`) owns market-data ingestion, server-side scanning, alert evaluation, and authenticated account data.
- **Next.js web** (`apps/web`) is the client: Clerk for identity, API/SSE for server state; anonymous mode may still use local preview paths.
- **Shared contracts** (`packages/contracts`) hold domain + API TypeScript types.
- **Shared fixtures** (`packages/fixtures`) hold golden JSON vectors; **Go and TypeScript indicator implementations must stay numerically identical**.

### Explicit non-goals

Do **not** implement unless the user explicitly asks and the design is updated:

- Trade execution or any exchange write path. **Paper trading is in scope**: orders are simulated inside the backend against sampled live prices, and nothing is ever sent to a Binance order or account endpoint. Never accept, store, or forward exchange API keys.
- Exchanges other than Binance spot. **Exception:** Binance USDⓈ-M futures *public market data* (mark price, funding, last price, exchangeInfo, leverage brackets) is in scope solely to price paper futures. No futures order or account endpoint, no COIN-M, no cross margin or hedge mode.
- Mobile push / email / third-party webhook alert channels (SSE + in-app + browser notifications only)
- Multi-tenant organizations or shared accounts
- Dropping client-side indicator code (it stays for optimistic UI; server is authoritative)

---

## Repository map

```
trade-for-life/
├── apps/
│   ├── web/                 # Next.js 16 + React 19 + TypeScript + Clerk + Tailwind
│   └── api/                 # Go module (Echo, pgx, sqlc, goose, Redis, Clerk SDK)
├── packages/
│   ├── contracts/           # Shared TS types (domain + API)
│   └── fixtures/            # Golden vectors (Go + Vitest parity)
├── deploy/                  # Production: single-VPS Docker Compose + Caddy (README inside)
├── openspec/                # Spec-driven change proposals (local; may be gitignored)
├── docker-compose.yml       # Local Postgres :55432, Redis :56379
├── pnpm-workspace.yaml
├── turbo.json
├── skills-lock.json         # Agent skills provenance
└── AGENTS.md                # This file
```

### Go binaries (`apps/api`)

| Command        | Role |
| -------------- | ---- |
| `cmd/api`      | HTTP API — stateless, horizontally scalable |
| `cmd/worker`   | Ingestion + scan + alerts — **single instance by design** |
| `cmd/migrate`  | Goose migrations — **never** run at API process startup |

Worker is single-instance because it holds Binance WebSocket connections and the shared request-weight budget (limits are per-IP).

---

## Commands

Root (JS/TS monorepo):

```bash
pnpm install
pnpm dev          # turbo run dev
pnpm build
pnpm test
pnpm typecheck
pnpm lint
pnpm format
```

Web package:

```bash
pnpm --filter @trade-for-life/web dev
pnpm --filter @trade-for-life/web test
pnpm --filter @trade-for-life/web fixtures:generate
```

API (from `apps/api`):

```bash
docker compose up -d   # from repo root
export DATABASE_URL='postgres://tfl:tfl@localhost:55432/tfl?sslmode=disable'
export REDIS_URL='redis://localhost:56379'
go run ./cmd/migrate
go run ./cmd/api
# optional: go run ./cmd/worker

go test ./...
sqlc generate          # after editing internal/store/queries/*.sql
```

Probes: `GET /livez`, `GET /readyz` (not under `/v1`). Resource API lives under **`/v1`**.

Production (single VPS, see `deploy/README.md`):

```bash
VERSION=$(git rev-parse --short HEAD) docker compose -f deploy/compose.yml up -d --build
```

Merges to `main` deploy automatically once CI passes (`.github/workflows/deploy.yml`, setup in `deploy/README.md` step 8). `migrate` runs as a one-shot service before the worker and API on every `up`. Where a section below says "worker, then API", use the staged rollout in `deploy/README.md`. A new env var the services need goes in `deploy/.env.example` as well as `apps/api/.env.example`; a new `NEXT_PUBLIC_*` var also needs a build arg in `apps/web/Dockerfile` and `deploy/compose.yml`.

---

## Skill routing (load these for better results)

Project skills live under `.agents/skills/` (often gitignored). Restore with `npx skills` using `skills-lock.json` when missing.

### Always: Go work

Before any Go coding, review, debugging, troubleshooting, or setup task, load the `samber/cc-skills-golang@golang-how-to` skill first — it routes to whichever other Go skills the task needs.

## Required Go skills

These MUST be applied on Go-related work even if the user does not name them:

- `samber/cc-skills-golang@golang-error-handling`
- `samber/cc-skills-golang@golang-safety`
- `samber/cc-skills-golang@golang-security`
- `samber/cc-skills-golang@golang-testing`
- `samber/cc-skills-golang@golang-context`
- `samber/cc-skills-golang@golang-database` — when touching Postgres/sqlc/pgx/migrations
- `samber/cc-skills-golang@golang-concurrency` — when touching worker, streams, scan loops, or shared budget
- `samber/cc-skills-golang@golang-observability` — when touching logging or cycle summaries

Also useful for this repo: `golang-code-style`, `golang-structs-interfaces`, `golang-design-patterns`, `golang-gopls`, `golang-troubleshooting`, `golang-performance`, `golang-lint`.

### Next.js / React / TypeScript

| Work | Load skill |
| ---- | ---------- |
| App Router, RSC, data fetching | `nextjs-app-router-patterns` |
| Performance, bundle, waterfalls | `vercel-react-best-practices` |
| Verify behavior in a running app | `next-dev-loop` (requires `next dev`) |
| Complex types, generics, utilities | `typescript-advanced-types` |

### Clerk / auth

| Work | Load skill |
| ---- | ---------- |
| Any Clerk task (router) | `clerk` |
| Next.js Clerk patterns | `clerk-nextjs-patterns` |
| Setup / env / keys | `clerk-setup`, `clerk-cli` |
| Webhooks / user sync | `clerk-webhooks` |
| Backend API / users list | `clerk-backend-api` |
| Custom UI / appearance | `clerk-custom-ui` |
| Auth E2E tests | `clerk-testing` |

### Spec-driven changes (OpenSpec)

| Work | Load skill |
| ---- | ---------- |
| Explore before changing | `openspec-explore` |
| Propose a change | `openspec-propose` |
| Implement tasks | `openspec-apply-change` |
| Archive completed change | `openspec-archive-change` |

---

## Stack conventions

### Authentication (Clerk)

- **Web:** `@clerk/nextjs` — `ClerkProvider`, `clerkMiddleware`. Middleware keeps the session fresh; **do not** use Next middleware as the sole authorization for account data.
- **API:** `clerk-sdk-go/v2` bearer verification. Owner key is **`claims.Subject` (Clerk user ID)** only.
- **Never** accept an account/user id from body, query, or custom header as the owner key.
- Check **`CLERK_AUTHORIZED_PARTIES`** (`azp` allowlist) in production.
- Auth rejections use a **uniform `401` message**; details go to logs with the request id — do not leak whether the token was expired vs wrong party.
- Without `CLERK_SECRET_KEY`, account routes must **not** be mounted (misconfig must not look like a client bug).

### HTTP API (`apps/api`)

- Framework: **Echo** (`net/http`-compatible so Clerk middleware wraps cleanly). Do not switch to Fiber/fasthttp without an explicit design change.
- Error envelope: `{ "error": { "code", "message", "details?" } }` via `internal/httpx`.
- Public market-data endpoints stay public; per-user endpoints require Clerk.
- CORS: exact `WEB_ORIGINS` only — no `*`.
- Rate limits: public per-address token bucket (process-local); account per-user; upstream Binance budget is the hard shared ceiling (Redis when available).
- `/v1/klines` must only fetch symbols in the stored universe (no arbitrary upstream spend).

### Data stores

| Store | Owns |
| ----- | ---- |
| **Postgres** | watchlists, settings, alert history, universe snapshot (`symbols`) |
| **Redis** | kline cache, weight budget, alert dedupe TTLs, SSE fan-out, live prices, market-stream snapshots and viewer interest |

- SQL: **sqlc** generates `internal/store/dbgen` — **never hand-edit generated code**. Edit `internal/store/queries/*.sql` then `sqlc generate`.
- Migrations: **goose** under `migrations/`; apply only via `cmd/migrate`.

### Logging (`apps/api`)

- Single-line **JSON** to stdout via `log/slog` (`time`, `level`, `msg`, `service`).
- **Redact** Authorization, session tokens, and connection strings before logging.
- Correlation: `request_id` on requests; scan cycles use cycle identifiers.
- Prefer one **cycle summary** line (numeric fields as JSON numbers) over per-symbol info spam.
- `error` = needs a human; `warn` = handled degradation.
- Metrics: Prometheus default registry on a separate listener, `METRICS_ADDR` (empty = off; `:9100` in `deploy/compose.yml`), served by `httpx.ServeMetrics` from `cmd/api` and `cmd/worker`. HTTP metrics are recorded in `httpx.AccessLog`, labelled by route template (`c.Path()`), never the raw URL. Never mount `/metrics` on the API's public Echo.
- Shipping: the `alloy` compose service (profile `grafana`, `deploy/config.alloy`) sends container logs and scraped metrics to Grafana Cloud; setup in `deploy/README.md` step 10.

### Web (`apps/web`)

- Next.js **App Router**, TypeScript strict, Vitest for unit tests.
- Domain/API types: prefer **`@trade-for-life/contracts`** over duplicating shapes.
- Client modules that call the API should stay free of React/Clerk where possible (inject `getToken`).
- Anonymous mode may use localStorage; signed-in state is server-owned (migration path on first sign-in).

### Telegram delivery (`apps/api/internal/telegram`)

Telegram is a first-class delivery channel for cross+confirm alerts. The architecture is split across four packages:

- **`apps/api/internal/crossover`** — pure-function detector that watches the (EMA7, EMA25) pair for a cross held across two consecutive closed candles (the "confirmation candle"). Evaluates `5m`, `15m`, `1h`, `4h` and `1d` (`SupportedTimeframes`) and records every confirm, but emits the `CROSSOVER_CONFIRMED` event on the Redis pub/sub channel `tfl.alerts.cross` only for `1h`, `4h`, `1d` (`AlertTimeframes`), so 5m/15m never reach Telegram; a cold 5m/15m detector replays 2h (`ShortCatchUpWindow`) instead of 48h, so a first deploy does not queue a backlog of catch-up rows ahead of the bot's live signals. Each event carries the entry context at the confirm candle: `bbMiddle` (mean close of the 20 candles ending there) and `volumeRatio` (its volume over the mean of the 20 before it), nil on a shorter series; the store writes them into `market_signals.details`. State persists in Redis under `tfl:cross:state:<symbol>:<timeframe>` with a 30-day TTL.
- **`apps/api/internal/telegram`** — `Client` (Bot API HTTP wrapper, honours 429 Retry-After as `*ErrRateLimited`), `Bot` (the /start &lt;token&gt; link flow), `MessageFormatter` (renders the Vietnamese text per the spec), `Dispatcher` (consumes the event stream, joins to delivery targets via Postgres, applies per-user SETNX dedupe at `tfl:tg:sent:<user>:<event_id>`, rate-limits at 25 msg/s global + 1 msg/s per chat).
- **Signal bot positions** — the worker's signal bot publishes a `telegram.BotPositionEvent` on `tfl.alerts.bot` for each position it opens or reverses into (`kind` `OPEN`, after the exits are placed; a publish failure is only logged) and for each of its positions that closes (`kind` `CLOSE`). Closes are found every tick from `signal_bot_decisions.close_notified_at` (migration `00013`), published, then marked, so closes during a worker restart are still announced; the close kind (stop-loss, take-profit, reversal, manual, liquidated, delisted) comes from `close_reason` and the closing order's `bot-…-<leg>`; net PnL is realized PnL minus fees, without funding; a reset is marked without a message. The dispatcher sends both to the owner's linked chat only, deduped at `tfl:tg:sent:<user>:bot:<event_id>` and `…:bot-close:<event_id>` because the event id is the crossover's. Pub/sub, so a message published while the dispatcher is down is lost.
- **Chat commands** — `/pnl` (futures PnL today, 7 and 30 UTC days, the bot's realized and unrealized PnL), `/positions`, `/bot` with `/bot on|off`, and `/help`, registered with `setMyCommands` at startup. Private chats only, answered for the user the chat is linked to (`GetTelegramUserByChat`), never for an id in the message. The bot package defines `CommandSource`; `cmd/telegram-dispatcher/commands.go` implements it from the futures, price and bot stores and marks positions like the API's account view. `PAPER_FUTURES_ENABLED` or `SIGNAL_BOT_ENABLED` off makes the matching commands say so. `/bot on|off` changes only the on/off switch and validates like `PUT /v1/paper/bot`.
- **Trading from chat** (OpenSpec change `telegram-position-management`) — `/close SYMBOL [PERCENT]`, `/sl|/tp SYMBOL PRICE|off`, `/long|/short SYMBOL MARGIN [LEVERAGE]`, and close 25/50/100% buttons under `/positions`, on paper futures only. No command trades: it previews and stores a `TradeAction` at `tfl:tg:pending:<token>` (2 min, `telegram.PendingStore`), and only the Confirm button (`c:<token>`, taken with `GETDEL`) acts, after re-resolving the chat's owner and checking the position id is unchanged; orders use `tg-<token>-c|s|t|o`. `cmd/telegram-dispatcher/trade.go` implements `PreviewTrade`/`ExecuteTrade` with `paperapi.FuturesTrader` and the futures bus publisher, built only with `PAPER_FUTURES_ENABLED`. On a bot position `/sl` and `/tp` amend the bot's own exit (`AmendStopPrice` takes `STOP_MARKET` and `TAKE_PROFIT_MARKET`) and never place a non-`bot-` order there, which would make the bot skip the symbol as manual exposure. A full chat close also cancels the symbol's non-bot `closePosition` exits. Opens are refused unless the symbol has no position and no open order. Integration tests: `cmd/telegram-dispatcher/trade_integration_test.go`.
- **`apps/api/cmd/telegram-dispatcher`** — single-instance binary. Runs the long-poll goroutine and the dispatcher consumer in parallel. Empty `TELEGRAM_BOT_TOKEN` → log `telegram.disabled` and exit 0.
- **`apps/web/src/app/settings/telegram`** — Clerk-gated settings page with two sections: link status and the per-watchlist direction table. Telegram alerts are **watchlist-only** — `ListTelegramDeliveryTargets` returns a user only when the symbol is on their watchlist.

New env vars (see `apps/api/internal/config/config.go`):

- `TELEGRAM_ENABLED` (default `false`) — feature flag. When false, the dispatcher is a no-op and the link endpoints return 503.
- `TELEGRAM_BOT_TOKEN` — Bot API token. Empty means "telegram disabled".
- `TELEGRAM_BOT_USERNAME` — the @handle without the leading `@`, used to build the deep link.
- `TELEGRAM_DISPATCH_RATE_PER_SEC` (default `25`) — process-local global rate-limit ceiling.
- `CROSSOVER_ENABLED` (default `false`) — producer-side flag read by `cmd/worker` only. Gates the cross+confirm detector that feeds `tfl.alerts.cross`. Deliberately separate from `TELEGRAM_ENABLED`: producer on with dispatcher off runs the detector against the live market without messaging anyone.

New tables (migration `00003_telegram.sql`):

- `telegram_link` — one row per user, FK'd to `user_settings` with `ON DELETE CASCADE`.
- `telegram_opt_out` — per-user symbol mute for general crossovers (cap 500, enforced at the API layer). Unused by the dispatcher since alerts went watchlist-only; table and endpoint kept.
- `telegram_watchlist_direction` — per-(user, symbol) direction preference with a CHECK constraint keeping the three valid values.

New endpoints (all under `/v1`, Clerk-gated):

- `POST /v1/telegram/link` — mint a one-time token; return the deep link.
- `DELETE /v1/telegram/link` — set `revoked_at` on the user's row.
- `GET /v1/telegram/status` — masked `chat_id` + opt-out count + direction count.
- `PUT /v1/telegram/opt-out` — replace the opt-out list.
- `PUT /v1/watchlist/:symbol/telegram-direction` — set one watchlist row's direction.

Integration tests: `go test -tags=integration ./apps/api/internal/...` against the local docker-compose stack. The non-integration suite is unaffected.

### Paper trading (`apps/api/internal/papertrade`)

Simulated Binance spot trading per Clerk user, gated by `PAPER_TRADING_ENABLED` (default `false`; off means `/v1/paper` is not mounted and the worker builds neither the matcher nor the equity jobs; the price feed still runs when `MARKET_STREAM_ENABLED` is on). Order semantics follow Binance's spot docs (checked 2026-10-06); a bullet says so where the simulator decides for itself. Fills are full, good-till-cancelled, and priced from the last-price sample, never from the book.

- **`internal/papertrade`** — pure engine, no I/O: validation against Binance filters, placement, strict trade-through triggering, stop and trailing triggers (`trigger.go`), OCO planning (`oco.go`), fees, locks, average cost, PnL, equity, top-ups (`deposit.go`). All amounts are `shopspring/decimal` rounded to 18 places; persist the exact `FillPlan.Fee` and `RestPlan.LockAmount` it returns and never recompute them.
- **Price feed** — the worker holds one `!miniTicker@arr` connection (`internal/binance/pricefeed.go`) and writes last prices to Redis hash `tfl:px` (`price|eventTimeMs`) plus `tfl:px:last`; `internal/prices` reads them. The 24h figures go to a separate hash (`tfl:t24`, see Market stream), so the `tfl:px` encoding that fills decode never changes. `/readyz` reports `price_feed` as degraded (still 200) when stale.
- **Store** — `internal/store` `PaperStore` (`paperstore.go`, plus `paperstore_triggers.go`, `paperstore_lists.go`, `paperstore_deposit.go`). Every mutation locks the `paper_accounts` row `FOR UPDATE` first and writes its `paper_activity` row in the same transaction; order status changes are conditional on `status='NEW'`. Rows carry an `epoch`; reset bumps it instead of deleting history.
- **Matcher** — worker keeps an in-memory index of open orders, updated from Redis channel `tfl.paper.orders` and fully reloaded every 60s; fills and triggers go through the store (`FillOrder`, `TriggerOrder`), never from the read loop. The store re-checks every reported fill or trigger, so a stale index can delay one but never invent one. The matcher skips bus messages of an order type it does not know, and `FillOrder` refuses an untriggered stop with an error, so deploy skew with an older worker stays visible rather than silent.
- **Money in SQL** is `NUMERIC(38,18)` mapped to `decimal.Decimal` by an sqlc override; money in JSON and `packages/contracts` is decimal strings.

Order types (`MARKET`, `LIMIT`, `LIMIT_MAKER`, `STOP_LOSS_LIMIT`, `TAKE_PROFIT_LIMIT`; statuses `NEW`, `FILLED`, `CANCELED`, and `EXPIRED` for the losing OCO leg). Not built: market-type `STOP_LOSS`/`TAKE_PROFIT`, OTO/OTOCO lists, iceberg, time-in-force other than GTC, partial fills.

- **Stop-limit** (`STOP_LOSS_LIMIT`, `TAKE_PROFIT_LIMIT`; needs `stopPrice`, `trailingDelta`, or both) — a limit that waits for a trigger. `STOP_LOSS_LIMIT` triggers when last ≤ stop for a SELL and ≥ stop for a BUY; `TAKE_PROFIT_LIMIT` the reverse. The trigger is **inclusive** (a touch triggers), unlike limit fills, which need a strict trade-through: for a protective stop the missed trigger is the harmful error. Only samples with a Binance event time after `accepted_price_time` count.
- **Stop placement** — a stop whose condition already holds against the reference price is refused with `PAPER_WOULD_TRIGGER_IMMEDIATELY` (so `stopPrice == last` is refused too; Binance does not document that edge, it is the simulator's call). A waiting stop reserves exactly what a resting limit at its limit price would (`RestLock`), so a triggered stop can always pay for its own fill.
- **Triggered stops stay `NEW`** — the trigger sets `working_time` (event ms of the triggering sample) and writes an `ORDER_TRIGGERED` entry. The DTO's `isWorking`/`workingTime` are false/null for a stop until then and true (acceptance time) for every other type. In the same transaction `TriggerOrder` converts the order: if its limit is marketable against the triggering sample (strict `Marketable`), it fills at once as a taker at the slipped sample price capped at the limit, which keeps a BUY inside its lock; otherwise it rests as a maker, and `working_time` is its maker gate, so the sample that triggered it can never also fill it. A stop whose limit equals its stop price therefore usually rests.
- **`LIMIT_MAKER`** (post-only) — refused with `PAPER_WOULD_MATCH_IMMEDIATELY` when it is strictly marketable against the last price; after that it rests and fills like a `LIMIT`, always as maker. Binance checks the best opposite book price inclusively, so one priced exactly at the last trade rests here where Binance might refuse it.
- **Trailing** (`trailingDelta` in basis points on a stop type, with or without `stopPrice`) — needs the symbol's `allowTrailingStop` (a NULL flag counts as not allowed) and a delta inside its `TRAILING_DELTA` bounds, else `PAPER_INVALID_TRAILING_DELTA`. "Above" bounds apply to `STOP_LOSS_LIMIT` BUY and `TAKE_PROFIT_LIMIT` SELL, "Below" to `STOP_LOSS_LIMIT` SELL and `TAKE_PROFIT_LIMIT` BUY; a symbol with no filter gets 10–2000. Tracking starts at the first sample after acceptance, or with a `stopPrice` at the first sample that meets the type's stop condition; that sample seeds the extreme with its own price (not the stop price), is recorded as `trailing_time`, and never triggers the order itself. A SELL tracks the highest price H and triggers at last ≤ H×(1−δ/10000); a BUY tracks the lowest L and triggers at last ≥ L×(1+δ/10000). The limit price stays fixed.
- **Trailing extreme** — held in the matcher's in-memory side map (keyed by order id, so the 60s reload does not reset it) and checkpointed to `paper_orders.trailing_extreme` off the hot path at most every 5s per order, with a monotonic update (`GREATEST` for SELL, `LEAST` for BUY), once more on shutdown, and by the trigger's own transaction. `TriggerOrder` takes whichever of the worker's extreme and the checkpoint is further from the market and recomputes the trigger from it, so a restarted or stale tracker can delay a trigger but never move the extreme back toward the price.
- **OCO** (`POST /v1/paper/orderList/oco`, Binance's legacy body) — a `LIMIT_MAKER` leg at `price` and a `STOP_LOSS_LIMIT` leg at `stopPrice`/`stopLimitPrice`, same side and quantity, optional `listClientOrderId`. The prices must straddle the last price strictly (SELL: `price` > last > `stopPrice`; BUY: `price` < last < `stopPrice`), else `PAPER_INVALID_OCO_PRICES`; a symbol without `ocoAllowed` is `PAPER_INVALID_ORDER`. No `TAKE_PROFIT` legs, no `trailingDelta` on a leg.
- **OCO funds and legs** — the list row holds the one reservation (a SELL list the base quantity, a BUY list the dearer leg at the larger fee rate) and both legs carry `locked_amount = 0`, so "released exactly once" is structural; Binance does not document how it reserves for a list, so this is the simulator's choice. When either leg fills, the same transaction expires the other leg (`EXPIRED`, `cancel_reason = 'OCO_TRIGGER'`, surfaced as `expiryReason`, an `ORDER_EXPIRED` entry), releases the reservation and closes the list (`ALL_DONE`). When the stop leg triggers, it expires the limit leg the same way but the list stays `EXEC_STARTED` and keeps its reservation until the stop leg fills (a taker conversion closes it at once) or is cancelled. Cancelling either leg, or `DELETE /v1/paper/orderList/:id`, cancels both and releases once; reset and delisting close lists too. Both legs count toward `PAPER_MAX_OPEN_ORDERS`, and `listClientOrderId` follows the `clientOrderId` idempotency rules, including refusing a key from before the last reset.
- **Sampling caveat** — prices arrive as 1-second mini-ticker samples, so a wick between two samples is invisible and a protective stop can fail to trigger where Binance's would. The inclusive trigger narrows that gap and does not close it; the web says so beside the stop form. Do not "fix" a missed trigger by loosening limit fills.
- **Top-up** (`POST /v1/paper/account/deposit {amount, clientRef?}`) — in one transaction under the account lock: a `paper_deposits` row, free USDT credited, `net_deposits` raised, an `ACCOUNT_DEPOSIT` entry. Two caps: `PAPER_TOPUP_MAX` per request and `PAPER_BALANCE_CAP` on starting balance plus `net_deposits` since the last reset (it counts what was put in, not what the account is worth, so it needs no prices and losing money first cannot raise the allowance); breaking either is `PAPER_DEPOSIT_LIMIT`, naming the amount, the limit and the room left. Reset zeroes `net_deposits`. A deposit is never profit: the account's `totalPnl` and each equity point's `pnl` are server-computed as equity − starting balance − `netDeposits`, the hourly snapshot stores `net_deposits` beside the balances it values, and the web plots `pnl`, not equity. `clientRef` is idempotent (`201`, then `200` and nothing credited on a replay, even after the deposit has pushed the account to its cap); the same ref with another amount, or one from before the last reset, is `PAPER_INVALID_ORDER`. The account response carries `topupMax` and `depositRemaining` so the UI does no money math.
- **Validation messages** — rejections for price, quantity and notional name the offending value and the limit, and the web shows them verbatim. `GET /v1/paper/rules/:symbol` serves tick and step size, quantity and notional limits, the trailing bounds, `allowTrailingStop`, `ocoAllowed` and the fee rates (`Cache-Control: private, max-age=3600`) so the web can snap inputs before submit. A new error code must land in `papertrade/errors.go`, `paperapi/errors.go` `statusByCode` (it fails closed to 500) and the contracts' `PaperErrorCode` together.

Env vars (`internal/config/config.go`): `PAPER_TRADING_ENABLED`, `PAPER_STARTING_BALANCE` (10000), `PAPER_MAKER_FEE` / `PAPER_TAKER_FEE` (0.001, a fraction), `PAPER_SLIPPAGE_BPS` (5), `PAPER_PRICE_STALE_AFTER` (10s), `PAPER_MAX_OPEN_ORDERS` (50), `PAPER_TOPUP_MAX` (100000), `PAPER_BALANCE_CAP` (1000000). Config refuses a top-up maximum above the cap or a starting balance at or above it.

Endpoints (all under `/v1/paper`, Clerk-gated): `GET /account`, `POST /account/reset`, `POST /account/deposit`, `POST /orders`, `GET /orders`, `DELETE /orders/:id`, `POST /orderList/oco`, `DELETE /orderList/:id`, `GET /fills`, `GET /activity?after=`, `GET /equity`, `GET /rules/:symbol`. Order DTOs carry `stopPrice`, `trailingDelta`, `trailingTime`, `trailingExtreme`, `isWorking`, `workingTime`, `orderListId` and `expiryReason`; order-list DTOs carry `contingencyType`, `listStatusType` and `listOrderStatus`; activity entries add `ORDER_TRIGGERED`, `ORDER_EXPIRED`, `ACCOUNT_DEPOSIT`, `orderListId` and `deposit`.

New tables and columns (migration `00009_paper_trading_parity.sql`, additive):

- `paper_order_lists` — one row per OCO list, `UNIQUE(account_id, list_client_order_id)`, holding `locked_asset`/`locked_amount` and `list_status` (`EXEC_STARTED` → `ALL_DONE`).
- `paper_deposits` — one row per top-up, `UNIQUE(account_id, client_ref)`, `amount > 0`.
- `paper_orders` gains `stop_price`, `trailing_delta`, `working_time`, `trailing_time`, `trailing_extreme`, `trailing_extreme_time`, `order_list_id` (cascades from the list), wider type and status CHECKs and a per-type trigger CHECK; `paper_accounts` and `paper_equity_snapshots` gain `net_deposits`; `paper_activity` gains `deposit_id`, `order_list_id` and the three new entry types; `symbols` gains the four `TRAILING_DELTA` bounds plus `allow_trailing_stop` and `oco_allowed`, parsed from exchangeInfo on each universe refresh.
- The daily prune also removes old-epoch deposits and lists. The down migration returns any funds still reserved by the orders and lists it deletes, then drops everything above, so only run it if the feature is abandoned.

Deploy order: apply the migration with `cmd/migrate`, then deploy the **worker**, then the **API**. A worker older than the API indexes a stop as a plain limit and errors on every sample (log noise, never a wrong fill); a new worker ignores unknown bus types, so the reverse skew is quiet.

### Paper futures (`apps/api/internal/paperfutures`)

Simulated Binance USDⓈ-M perpetuals per Clerk user: isolated margin, one-way mode, gated by `PAPER_FUTURES_ENABLED` (requires `PAPER_TRADING_ENABLED`; off means `/v1/paper/futures` and `/v1/futures` are not mounted and the worker opens no futures connection). Spec and design: OpenSpec change `paper-futures-trading`.

- **Market data** — public only. REST `https://fapi.binance.com` with its own Redis weight budget (futures weight is counted separately from spot). Streams on `wss://fstream.binance.com/market/stream`: the legacy `/stream` and `/ws` paths accept a connection and then send nothing, so a silent socket there is this, not an outage. Universe is USDT `PERPETUAL` in `TRADING`; `TRADIFI_PERPETUAL`, quarterlies and other margin assets are dropped.
- **Brackets** — `GET /fapi/v1/leverageBracket` is signed, so never call it. Brackets come from Binance's public website endpoint (`www.binance.com/bapi/futures/v1/friendly/future/common/brackets`, unofficial, fail soft, refreshed daily), then a committed snapshot, then a conservative fallback. Its numbers are JSON floats: decode with `json.Number`, never `float64`.
- **Money** — the futures wallet starts empty and is funded by transfers from the spot paper account; both sides carry `net_transfers`, which is never profit and never counts toward `PAPER_BALANCE_CAP`. Lock order is always `paper_accounts` then `paper_futures_accounts`. A spot reset clears the futures wallet too (shared epoch), whatever the flag says, or reset-then-transfer would mint money.
- **Liquidation** — on every fresh mark sample, inclusive: margin + uPnL(mark) ≤ maintenance margin. Decided by that condition from stored values, never by comparing against the displayed liquidation price. A missed liquidation is a free bailout, so the conservative direction here is the opposite of fills.
- **Funding** — settled at each `nextFundingTime` from the stream (intervals are 1h, 4h or 8h per symbol), at the realized rate and mark from `GET /fapi/v1/fundingRate`, on the position size held at that time (`position_amt_after` of its last fill before T), once per position and time.
- **Chart data** — `GET /v1/futures/klines?symbol=&timeframe=` (public, mounted with `PAPER_FUTURES_ENABLED`) is `/v1/klines` over the futures universe: same parameters, response and errors (404 for a symbol not listed as an eligible perpetual), fetched from `/fapi/v1/klines` through `FuturesClient` on the futures budget (a 500-candle request weighs 5, `FuturesKlineWeight`) and cached under `binance:fapi:klines:*` by its own `marketdata.FuturesKlines`, so neither cache nor singleflight is shared with spot. The futures mini-ticker's 24h window is kept and written to `tfl:ft24` in the `tfl:t24` encoding; `tfl:flast` and `tfl:fpx` are unchanged. The live book, trades and candle are the futures market stream (see Live market stream).

### Live market stream (`apps/api/internal/marketstream`)

Depth, trades, the forming candle and 24h stats for the symbols people are viewing, so the browser opens no Binance connection of its own. It is gated by `MARKET_STREAM_ENABLED` (default `false`) in **both** binaries and is independent of paper trading. Off, `/v1/market/stream` is not mounted (404), the worker opens no focus connection, and the workspace shows "live market data off" while trading and closed candles keep working. The mini-ticker feed (and so `tfl:t24`) runs when either flag is on; the matcher and equity jobs stay paper-only.

- **Path** — worker `binance.FocusStream` → Redis → per-replica API hub → SSE. Only the worker holds a Binance connection; an API replica only reads Redis.
- **Focus stream** (`internal/binance/focusstream.go`, `focusparse.go`; worker `cmd/worker/marketstream.go`) — one combined-stream socket outside the kline pool, carrying `depth20@100ms`, `aggTrade` and `kline_<tf>` for the five timeframes of each focused symbol (seven streams a symbol). The socket is closed while nothing is viewed. Subscription changes are coalesced on a 1s tick, at most one `UNSUBSCRIBE` and one `SUBSCRIBE` frame, to stay under Binance's 5 incoming messages per second. The parsers match keys exactly (`aggTrade`'s `m`/`M` and `e`/`E` collide under Go's case-insensitive JSON matching) and keep forming kline frames, which the closed-candle parser drops.
- **Interest** — Redis ZSET `tfl:md:interest` (member `SYMBOL`, score expiry ms). Each API replica `ZADD GT`s the symbols it serves every 15s with a 45s expiry; the worker polls every second, prunes the expired, intersects with the eligible universe and focuses the newest `MARKET_STREAM_MAX_SYMBOLS`. A ZSET rather than pub/sub: a lost message would leave a viewed symbol dark, while a score just expires and heals; the 45s linger stops a page reload from churning subscriptions.
- **Publishing** — one pub/sub channel per symbol, `tfl.md.<SYMBOL>`, carrying `{kind, …}` envelopes, plus a snapshot key per kind so a new viewer starts from current state: book `tfl:md:depth:<SYMBOL>` (5s TTL), trades `tfl:md:trades:<SYMBOL>` (newest 50, 2m), forming candle `tfl:md:kline:<SYMBOL>:<tf>` (2m). Depth is a full top-20 snapshot, published latest-wins at most 5/s; trades batch every 250ms; every kline frame goes out. `tfl:md:last` is the worker's last publish (or idle heartbeat) time, read by `/readyz` (`market_stream` degraded, still 200). A bounded queue keeps Redis off the socket's read loop and drops frames rather than block; a dropped book frame costs nothing because the next one replaces it.
- **24h ticker** — the mini-ticker parser also keeps `o,h,l,v,q`; a separate writer stores hash `tfl:t24` (`SYMBOL → o|h|l|c|v|q|eventMs`), which the hub reads once a second. Thin pairs update only when they trade.
- **API hub** — one go-redis PubSub per replica, ref-counted per symbol with subscribe and unsubscribe serialized. Each client gets a latest-wins book slot and a bounded event queue; a client that falls behind is cut off and reconnects to a fresh snapshot.
- **Endpoint** — `GET /v1/market/stream?symbol=&interval=` on the public group (same session rule and address limit as `/v1/scan`). A malformed or ineligible symbol or an unknown interval is `400`. The caller key is the verified account, else the address; over `MARKET_STREAM_MAX_PER_CALLER` (4) or the replica's `MARKET_STREAM_MAX_STREAMS` (1000) is `429`, both process-local; an unreachable hub or snapshot is `503`. Events: `ticker`, `depth`, `trades`, `kline` (the requested interval only) and `status`, sent as a snapshot first, then live, with `: ping` every 15s; `status` is `stale` after 10s without data for the symbol and `live` when it resumes. Headers `Content-Type: text/event-stream`, `Cache-Control: no-cache`, `X-Accel-Buffering: no`, no gzip. The 60s server `WriteTimeout` is cleared per stream in favour of a rolling 10s per-write deadline, and `RegisterOnShutdown` ends open streams so a deploy does not hang.
- **Header tickers** — `GET /v1/market/tickers?limit=` (1–50, default 20; public group) serves the busiest pairs from `tfl:t24` by quote volume, minus a curated list of stablecoin and euro pegs (`peggedSymbols` in `marketstream/tickers.go`), in the stream's ticker shape. Mounted when either `PAPER_TRADING_ENABLED` or `MARKET_STREAM_ENABLED` is on (the worker's price-feed condition), else 404; the scanner header's `TickerStrip` polls it every 5s and hides on 404.
- **Futures stream** — the same path for USDⓈ-M perpetuals at `GET /v1/futures/market/stream?symbol=&interval=` (identical events, limits and 400/429/503 rules; eligibility is the futures universe), mounted only when `MARKET_STREAM_ENABLED` and `PAPER_FUTURES_ENABLED` are both on. Each market's Redis names live in a `marketstream.Keys` (`SpotKeys` is today's `tfl:md:*`/`tfl.md.`/`tfl:t24`/`market_stream`, unchanged; `FuturesKeys` is `tfl:fmd:*`/`tfl.fmd.`/`tfl:ft24`/`futures_market_stream`), threaded through the hub, handler, publisher, interest poller and readiness. fstream serves `depth20@100ms` only on `wss://fstream.binance.com/public` and `aggTrade`/`kline_<tf>` only on `.../market`, so the worker runs two `FocusStream`s (`StreamNames`: `FocusDepthStreamNames`, `FocusMarketStreamNames`) under one interest poller; each socket keeps its own control budget and the futures symbols share `MARKET_STREAM_MAX_SYMBOLS`. Futures depth frames are `depthUpdate` events (`u`, `b`, `a`) parsed into the spot `depth` payload. Worker logs carry `"market":"spot"|"futures"`.
- **Web** — `apps/web/src/lib/trade/marketStream.ts` reads the stream with `fetch` and a `ReadableStream`, because `EventSource` cannot send `Authorization`. It takes a fresh `getToken()` on every attempt, reconnects with jittered exponential backoff (the proxy's maximum request duration is unknown, so reconnecting is mandatory) and treats 45s of silence as a dead connection. Frames land in an external store (`marketStore.ts`) that components subscribe to by slice, so a depth tick re-renders the book and nothing else.
- **Env vars** — `MARKET_STREAM_ENABLED`, `MARKET_STREAM_MAX_SYMBOLS` (25, worker only, 1–100), `MARKET_STREAM_MAX_PER_CALLER` (4, API only), `MARKET_STREAM_MAX_STREAMS` (1000, API only). Validated even while the flag is off.
- **Rollout** — migration, worker, API as in Paper trading, with the flag off. Then set `MARKET_STREAM_ENABLED=true` on the worker, check `tfl:md:last` and `/readyz`, then on the API, then ship the web build. The futures stream follows the same order (check `tfl:fmd:last` and `futures_market_stream`); a worker older than the API only leaves the futures stream empty and degraded.

### Signals feed (`apps/api/internal/signalapi`)

A public, market-wide feed of confirmed EMA7×EMA25 crossovers, gated by `SIGNALS_ENABLED` (default `false`). Off, `/v1/signals` is not mounted, so the page shows "not enabled", and the worker records nothing.

- **Recording.** `crossover.Publisher` takes an optional `Recorder`, which the worker sets to `store.SignalStore`. `publishOne` records each confirmed cross before publishing it. The two outputs are independent: a DB failure never costs a Telegram alert, and the reverse holds too. Record failures appear as `record_failures` in the `telegram.cross.cycle` summary.
- **Store.** Table `market_signals` (migration `00006`) is unique on the producer's `event_id`, and the insert is `ON CONFLICT DO NOTHING`. `seq` is the paging cursor, which is safe only while the single-instance worker is the only writer. Prices are `NUMERIC(38,18)`.
- **Retention.** The worker prunes rows older than `SIGNALS_RETENTION` (Go duration, default `720h`, minimum `24h`). It runs on start and then hourly, in batches of 500, under advisory lock `4_820_117`.
- **Config.** The worker refuses to start with `SIGNALS_ENABLED=true` when nothing can record: `CROSSOVER_ENABLED=false` and `SIGNAL_KINDS` empty (`Config.CheckWorker`). It also refuses `SIGNAL_KINDS` naming a kind while `SIGNALS_ENABLED=false`. The API reads neither `CROSSOVER_ENABLED` nor `SIGNAL_KINDS`.
- **Kinds.** Beyond the crossover, `SIGNAL_KINDS` (comma list of `RVOL_SPIKE`, `DONCHIAN_BREAKOUT`, `SQUEEZE_BREAKOUT`; default empty) turns on stateless detectors in `internal/signaldetect`. Each evaluates only the newest closed candle of every `1h`/`4h`/`1d` series (`signaldetect.Timeframes`, its own list: the crossover's 5m/15m do not apply) against the candles before it, keeps no Redis state, and derives its event id from kind, symbol, timeframe and candle open time, so a repeat is absorbed by the unique `event_id`. `signaldetect.Sink` records through `SignalStore.RecordSignal`, keeps a small in-process set of recorded ids (current and previous candle per timeframe) and logs one `signals.detect.cycle` line per timeframe. `scanloop.NewFanOutSink` feeds the series to the crossover publisher and the sink; the new kinds never reach `tfl.alerts.cross` or Telegram. Thresholds are constants in `internal/signaldetect/signal.go`; change them there and in the spec together. Rows carry `details JSONB`; `ema_fast`, `ema_slow` and `cross_open_time` are null for every kind but a crossover (migration `00010`, with a CHECK that a crossover has all three). `GET /v1/signals` adds the `kind` filter and `details`, and serves `emaFast`, `emaSlow` and `crossOpenTime` as `null` for the new kinds.
- **Endpoint.** `GET /v1/signals` sits on the public group, with the same access rule and rate limit as `/v1/scan`. It returns signals newest first. Optional filters: `timeframe` (`5m|15m|1h|4h|1d`), `direction` (`UP|DOWN`), `symbol` (comma list, ≤ 50), `before` (cursor) and `limit` (1–100). The response is `{ signals, nextBefore }`.
- **Web.** `/signals` is a tab shell; tabs are data in `app/signals/page.tsx`. The Signals tab polls every 30 s while visible. "Watchlist only" sends the watchlist as the `symbol` filter, so the API never needs the caller's identity.

### News feed (`apps/api/internal/news`, `apps/api/internal/newsapi`)

The worker polls public news sources and stores headlines tagged with the USDT pairs they name. It is gated by `NEWS_ENABLED` (default `false`). Off, `/v1/news` is not mounted and the worker polls nothing.

- **Sources** (`NEWS_SOURCES`, default all):
  - `binance`: Binance's public CMS JSON for the listing, delisting and latest-news catalogs. The endpoint is unofficial, so the source must fail soft.
  - RSS 2.0 feeds: `decrypt`, `bitcoinmagazine`, `coindesk`, `cointelegraph`. CoinDesk's and Cointelegraph's terms forbid automated collection; the principal accepted that risk, and `NEWS_SOURCES` drops them without a code change.
- **Stored data.** Only headline, link, publish time, source, category and symbols. Never article bodies.
- **Links.** A link must be http(s) on the source's own domain; `utm_*` parameters are stripped. The web checks the scheme again (`safeHref`).
- **Polling** (`news.Poller`, in the single-instance worker):
  - Polls at start and every `NEWS_POLL_INTERVAL` (default `5m`, minimum `1m`), visiting sources one after another.
  - Requests are conditional (ETag / Last-Modified).
  - A failing source does not stop the others.
  - Each cycle emits one `news.poll` summary line with per-source counts.
  - If the USDT universe is empty or cannot be loaded, the cycle is skipped. Storing items untagged would be permanent.
- **Tagging** (`news.Tagger`):
  - all-uppercase tokens (with optional `$`), minus a stoplist of word-like tickers (`AI`, `ONE`, `ETF`, …);
  - `(TICKER)` groups in Binance titles, which override the stoplist;
  - a curated name map for majors ("Bitcoin" → BTC).

  Extend the stoplist and the name map deliberately; never generate them.
- **Store.**
  - Table `news_items` (migration `00008`) is unique on `(source, external_id)`.
  - The feed is ordered and keyset-paged by `(published_at, id)`. The cursor is `<millis>_<id>`.
  - Symbol filtering uses a GIN index.
  - Items are pruned by publish time past `NEWS_RETENTION` (default `720h`), hourly, under advisory lock `4_820_118`.
- **Migration numbering.** The paper-trading-parity migration is `00009_paper_trading_parity.sql`, and the sequence has no `00007`. `cmd/migrate` runs goose without `allowMissing`, so a database that has applied `00009` refuses any migration numbered below it: new migrations must be numbered above `00009`.
- **Endpoint.** `GET /v1/news` sits on the public group. Optional filters: `source`, `category` (`news|listing|delisting`), `symbol` (≤ 50), `before` and `limit`. The response is `{ items, nextBefore }`.
- **Web.**
  - The News tab of `/signals` polls every 60 s while visible.
  - `?symbol=` filters the tab, and symbol chips set it.
  - Each Signals row links to `/signals?tab=news&symbol=<SYMBOL>`.

### Signal bot (`apps/api/internal/signalbot`)

A per-user bot that trades confirmed EMA7×EMA25 crossovers in the user's paper futures wallet, gated by `SIGNAL_BOT_ENABLED` (default `false`). The worker refuses it without `PAPER_FUTURES_ENABLED`, `SIGNALS_ENABLED` and `CROSSOVER_ENABLED` (`Config.CheckWorker`); the API mounts `/v1/paper/bot` only with `PAPER_FUTURES_ENABLED` on too. Spec and design: OpenSpec change `signal-bot`.

- **Intake.** The worker polls `market_signals` (kind `CROSSOVER_CONFIRMED`) after the one-row cursor `signal_bot_cursor` every `SIGNAL_BOT_POLL_INTERVAL` (5s). First start sets the cursor to the newest stored signal, so history is never traded. The cursor advances only once every applicable user has a decision; an infrastructure error stops the tick and the signal is retried.
- **Who.** A signal applies to a user whose bot is enabled, set to the signal's timeframe (`5m|15m|1h|4h|1d`, one per bot) and, with `symbolScope` `WATCHLIST` (default), who has the symbol on their watchlist; `ALL` follows every symbol, so expect a decision row per signal (mostly skips once max positions is reached). Only those pairs write a `signal_bot_decisions` row (unique per user and event).
- **What.** `UP` opens a long, `DOWN` a short: a `MARKET` entry of margin × leverage / last, then a `STOP_MARKET` and a `TAKE_PROFIT_MARKET`, both `closePosition` on `MARK_PRICE`, priced from the average entry. Same direction holds. An opposite signal follows `onOpposite`: `REVERSE` (default) closes (`MARKET` reduce-only, leg `x`), cancels the bot orders on the symbol, then opens; `CLOSE` closes (leg `c`), cancels and opens nothing, recorded as status `CLOSED` with no position (close kind `SIGNAL_CLOSE`); `IGNORE` keeps the position (`OPPOSITE_IGNORED`). `direction` `LONG`/`SHORT` stops a flat symbol opening the other side (`DIRECTION_FILTERED`), and a reverse into a filtered direction only closes. Entry filters (`signalbot.EntryFilter`, read from the signal's `details`): `entryBollinger` opens a long only at or above `bbMiddle` and a short only at or below it; `minVolumeRatio` (0 off, else 1–10) needs `volumeRatio` strictly above it. A failing or missing value skips a flat symbol (`ENTRY_FILTERED`, message names the value) and turns a reverse into a close, like the direction filter. Close vs EMA7 needs no filter: the confirm rule already requires it. All of this is `signalbot.Decide`, shared with the backtest; the direction filter is never applied in SQL, since an unwanted direction must still reach a bot holding the opposite position. Stale (`SIGNAL_BOT_MAX_SIGNAL_AGE`, 5m) or catch-up signals are skipped. Checks, in order: eligible perpetual, max bot positions, fresh futures last price, stop-loss inside `100/leverage − first-tier maintenance %`, minimum quantity and notional.
- **Ownership.** A position is the bot's only when a decision row names it; an order is the bot's only when its `clientOrderId` starts with `bot-` (`bot-<32 hex of event id>-e|sl|tp|x|f`). Any other position or open order on the symbol makes the bot skip it (`MANUAL_EXPOSURE`) and touch nothing there, leverage included. The bot never transfers funds; an empty wallet is `WALLET_UNFUNDED`.
- **Order of writes.** Entry, then the decision row, then the exits. A crash between entry and decision is resumed by finding the entry's `clientOrderId`; a crash before the exits is repaired by the reconcile sweep.
- **Reconcile** (every tick, before new signals): cancel bot orders on symbols with no open bot position (futures has no OCO, so a closed position's losing exit stays `NEW` until its own trigger), and re-place missing exits of open bot positions under their original ids. An exit the user cancelled is not placed again (logged once). An exit refused as would-trigger-immediately closes the position at market and rewrites the decision to `FAILED` / `EXIT_WOULD_TRIGGER`. With `trailingStop` `EMA7` (`signalbot/trailing.go`), once per candle of the bot's timeframe that closed after the entry, EMA7 of the cached **spot** series (`KlineCache.GetStored`, no upstream weight) becomes the stop when it is further toward the price (`TrailStop`: a long's stop only rises, a short's only falls). The `-sl` order is amended in place (`PaperFuturesStore.AmendStopPrice` under the account lock, then `FuturesTrader.AmendStop` re-announces it on the bus); if the stop would trigger at once the candle closed beyond EMA7, so the position closes at market under leg `ts`. Close kind `TRAILING_STOP` covers leg `ts` and a `-sl` fill in profit (a stop starts on the losing side, so only a trailed one exits there). The amend writes no activity entry.
- **Order path.** `paperapi.FuturesTrader` is the futures placement path without HTTP (rules, validation, fresh prices, store, bus announce). The futures handlers and the bot both use it; the worker builds it with the Redis bus publisher so the matcher indexes bot exits at once.
- **Endpoints** (Clerk-gated): `GET /v1/paper/bot` (stored config or defaults: disabled, 4h, 100 USDT, 3×, 5 positions, sl 2%, tp 4%, `direction` `BOTH`, `symbolScope` `WATCHLIST`, `onOpposite` `REVERSE`), `PUT /v1/paper/bot` (full replace; the later options may be omitted and then take their defaults (`entryBollinger` false, `minVolumeRatio` `0`, `trailingStop` `OFF`), so a web older than the API keeps saving; out of bounds is `400 PAPER_INVALID_BOT_CONFIG` naming the field and limit). Convert between `store.SignalBotConfig` and `signalbot.Config` only with `signalbot.ConfigFromStore` and `Config.Store`, so no path drops a field, `GET /v1/paper/bot/decisions?before=&limit=`, `GET /v1/paper/bot/trades` (closed bot positions, newest 50, with net PnL = realized − fees and the close kind, plus a summary over every stored one; reset closes are left out). Decisions are pruned with `SIGNALS_RETENTION`.
- **Migration** `00012_signal_bot.sql`: `signal_bot_config`, `signal_bot_decisions`, `signal_bot_cursor`. Rollout: migrate, deploy worker and API with the flag off, then turn it on in the worker, then the API. `00014_signal_bot_options.sql` adds `direction`, `symbol_scope`, `on_opposite` (defaults are the old behaviour) and the `CLOSED` status; deploy migration, worker, API, then web (an API older than the web refuses the new PUT fields). `00015_signal_bot_entry_trailing.sql` widens the timeframe CHECK to `5m`/`15m` and adds `entry_bollinger`, `min_volume_ratio`, `trailing_stop`; same order. Its down parks 5m/15m bots on `1h`, disabled.
- **Web.** `/paper/futures/bot` (`app/paper/futures/bot/page.tsx`) is the bot's page: settings form with a risk preview (`BotSettingsForm`, `lib/futures/bot.ts` `botRisk`), performance tiles, open bot positions, a filterable decision log with paging, closed trades and the backtest. Bot positions there are the open positions carrying a `bot-` exit order (`botPositions`), not those named by the loaded decisions. The futures dock's Bot tab (`BotPanel`) shows when `GET /v1/paper/bot` answers: a summary, the latest decisions and a link to the page. Shared parts: `useSignalBot` (hooks), `BotTables`, `BotSummary`, `components/ui/Segmented`.
- **Backtest** (OpenSpec change `signal-bot-backtest`). `POST /v1/paper/bot/backtest` (Clerk-gated, mounted with `/v1/paper/bot`) replays the stored crossovers of one timeframe in `[from, to)` (≤ 90 days, bounded in practice by `SIGNALS_RETENTION`) for **every** symbol, not the watchlist, and returns a summary, skip counts and up to 1000 trades. It writes nothing. The pure simulator is `signalbot/backtest.go`: one chronological loop over all symbols, live order of checks (`Decide`, `NOT_PERPETUAL`, `MAX_POSITIONS`, `PRICE_UNAVAILABLE`, `STOP_BEYOND_LIQUIDATION`, `BELOW_MIN_NOTIONAL`, then `WALLET_UNFUNDED`/`REJECTED` from `PlanFill`), and every fill through `paperfutures.TakerPrice` + `PlanFill`, so money matches the engine. Entry is the open of the 15-minute **mark-price** candle at the confirmation close (a 5m confirm inside a 15-minute candle waits for the next one); entry filters apply as live; a `trailingStop` of `EMA7` is refused with `400`, since the replay has no spot EMA7 to trail on; exits trigger inclusively on candle high/low, the stop wins a candle that touches both, a candle opening past the stop fills at its open; no funding (like the trades view). Catch-up signals are traded, unlike live. `direction` and `onOpposite` apply as live (a close-only exits at the signal candle's open, kind `SIGNAL_CLOSE`); `symbolScope` does not, the backtest is always every symbol. Candles come from `/fapi/v1/markPriceKlines` (`FuturesClient.FetchMarkKlines`) in epoch-aligned 499-candle pages (weight 2); closed pages are cached at `tfl:bt:mark:<SYMBOL>:<page>` for 7 days (`signalbotapi/markpages.go`). One run may spend 400 uncached weight; over it, a 50 s timeout, or a second run by the same user answers `503 PAPER_BACKTEST_BUSY` with `Retry-After: 60` and never a partial result. The bot page's Backtest section (`components/futures/BotBacktest.tsx`) runs the form's current settings, saved or not.

### Admin dashboard (`apps/api/internal/adminapi`)

Per-user view and admin actions at `/admin` (web) and `/v1/admin` (API). Spec and design: OpenSpec change `admin-dashboard`.

- **Who.** `ADMIN_USER_IDS` (API only; comma list of Clerk ids, each `user_…`; needs `CLERK_SECRET_KEY`). Unset uses `config.DefaultAdminUserIDs` (the principal's account) when Clerk is configured; set to empty, `/v1/admin` is not mounted. Admin is the verified subject being on the list, nothing else. A signed-in non-admin gets the router's `404`; a caller with no session gets the usual `401`.
- **Owner swap.** Under `/v1/admin/users/:userId/...`, the `targetUser` middleware validates the id, keeps the admin in `adminapi.ActorFromContext`, adds `admin_actor` and `target_user` to the request logger, and puts the target on the context with `auth.ContextWithOwner`. The existing user handler then runs unchanged, with the user's own DTOs and validation. This is the only place where an owner comes from the request.
- **Route table.** `adminapi.Register` mounts named handlers only, each behind the feature flag that mounts it for users:
  - reads: settings, watchlist, Telegram status, spot account/orders/fills, futures account/positions/orders, bot config/decisions/trades;
  - writes: `PUT` settings, watchlist and bot config, paper reset, Telegram unlink, ban and unban.

  The paper and futures reads check `AdminStore.PaperPresence` first and answer `404 ADMIN_NO_PAPER_ACCOUNT` when the account does not exist yet, because those handlers create the account on first use.

  Never mounted: order, OCO, deposit, transfer, leverage or margin calls, backtests, Telegram link minting, opt-out and direction writes. `TestRegisteredRoutesAreExactlyTheTable` pins the set, so a new admin route is a deliberate change.
- **Writes.** The `write(action)` middleware first checks that the target exists in Clerk (`404 ADMIN_USER_NOT_FOUND` otherwise, so a typo creates no rows). It then inserts an `admin_audit_log` row (migration `00016`: actor, target, action, method, path and the JSON body) before the handler runs. A failed insert is a `503`, and nothing changes. The log holds Clerk ids only, never emails or tokens.
- **Ban.** Admins (the caller included) cannot be banned (`400 ADMIN_CANNOT_BAN_ADMIN`). Otherwise the ban turns the signal bot off (`AdminStore.DisableSignalBot`), unlinks Telegram, then calls Clerk `user.Ban`. Bot first, because the worker never asks Clerk. If Clerk fails, the bot stays off and the API answers `502 ADMIN_UPSTREAM_FAILED`. A session token issued before the ban stays valid until it expires (Clerk, about 60 s). It also unlinks Telegram (`telegramapi.Handlers.Revoke`, after the bot and before Clerk; a failure answers 500 and Clerk is not called), because the dispatcher never asks Clerk and a linked chat can trade. Unban re-enables neither the bot nor the link.
- **User list.** `GET /v1/admin/users?offset=&limit=&query=&filter=` (OpenSpec change `admin-overview`) joins `AdminStore.UserSummaries` for the page's ids. A user with no `user_settings` row still appears, with empty flags. The response is `{ users, totalCount, filter }`, where `filter` echoes the filter that was applied, and the web labels the list filtered only on that echo. Paging depends on the filter:
  - **No filter, or `filter=banned`:** Clerk pages and counts (`user.List`, newest first, limit ≤ 100). `banned` combines with `query`.
  - **`bot_on`, `bot_open` or `telegram`:** Postgres pages and counts, by `user_settings.created_at` (`AdminFilteredUserIDs`), and Clerk is asked only for that page's ids (`ListByIDs`, ≤ 100). Each predicate is the summary column's own SQL expression. A user Clerk no longer has is still listed, with `clerkMissing: true`. Combining one of these with `query` is `400`.
- **Bot figures.** Each row carries `openBotPositions`, `botTradeCount` and `botNetPnl`.
  - An open bot position is a decision (`OPENED`/`REVERSED`) whose position has no `closed_at`.
  - Trades and net PnL are the rows of `ListSignalBotTrades`, so they equal the user's `/paper/bot/trades` summary: realized − fees, `RESET` closes left out.
  - `botNetPnl` is `null` with no trades, and only covers trades within `SIGNALS_RETENTION`.

  Change these definitions in `queries/admin.sql` together.
- **Overview.** `GET /v1/admin/overview` serves the totals strip: Clerk `user.Count` for all and for banned users (`null` when Clerk fails, still `200`), plus `AdminOverviewTotals` from Postgres. `GET /v1/admin/audit?target=&before=&limit=` pages the log; with no `target` it lists every target, which the overview's activity section (`AuditTab` without `userId`) uses. There is no migration. Deploy the API before the web, since an older API ignores `filter`.
- **Web.** `/admin` and `/admin/users/[userId]` (`components/admin`). `lib/api/adminClient.ts` holds the admin-only calls. `adminScopedFetch(userId)` rewrites `/v1/...` to `/v1/admin/users/:userId/...`, so the existing Account, Paper, PaperFutures and Telegram clients and `BotSettingsForm` work on the target unchanged. The user page is laid out for debugging one user (OpenSpec change `admin-user-debug-view`):
  - a stat strip (account, bot, futures available and bot positions, Telegram) and the destructive actions in the header;
  - tabs in `?tab=` (`bot`, `trading`, `trace`, `settings`, `audit`), each a component in `components/admin/user/`;
  - the Bot tab reuses the user's bot page parts (`useSignalBot`, `BotSummary`, `BotPositionsTable`, `BotDecisionLog` shared with `/paper/futures/bot`, `BotTradesTable`), with no backtest;
  - the Signal trace tab joins `GET /v1/signals` crossovers to the user's decisions on `eventId` (served on every bot decision) and labels the unmatched ones with `lib/admin/trace.ts` `traceSignals`.

  The header link shows when `GET /v1/admin/me` is 200 (`useIsAdmin`); the API is the only authorization.

### Indicator / scan parity (critical)

1. **Fixtures are the cross-language spec.** Generate once, then freeze (`packages/fixtures/README.md`).
2. Intentional algorithm change order:
   1. Regenerate and **review** fixture diffs.
   2. Update **both** Go and TypeScript implementations.
3. Never regenerate fixtures only to silence a failing test.
4. Hand-written tests (`ema`/`trend`/`mtf`/`scanEngine`) remain the correctness proof; goldens are the **parity** mechanism.
5. Generator lives in the web package: `pnpm --filter @trade-for-life/web fixtures:generate`.

---

## Coding standards

### General

- Match existing style, naming, and package layout in the files you touch.
- Prefer small, focused diffs; no drive-by refactors or unsolicited docs.
- Do not commit secrets, `.env*`, or credentials.
- Prefer project types and envelopes already defined in contracts / `httpx` over inventing parallel shapes.

### Go

- Package layout: `cmd/*` mains, domain logic under `internal/*`.
- Propagate `context.Context`; honor cancellation on I/O and long loops.
- Wrap errors with `%w`; use stable API error codes for handlers.
- Table-driven tests; keep golden tests reading shared fixtures.
- After SQL changes: `sqlc generate` and ensure migrations stay reversible where the project already supports down migrations.

### TypeScript / React

- Prefer function components and hooks.
- Keep server-authoritative data flowing through the API client. The browser issues no Binance REST
  request and keeps no request-weight budget of its own — the backend owns the one shared budget.
  The public kline WebSocket (`lib/binance/klineStream.ts`, used by the scanner) is the only direct
  Binance connection the web app still holds, and it stays only until the API exposes server-side
  candle-close fan-out. The `/paper` workspace opens none: book, trades, the forming candle and 24h
  stats all arrive through `GET /v1/market/stream`.
- When changing shared domain types, update `packages/contracts` and both consumers.

### Commits / PRs

- Prefer clear, complete-sentence commit messages that explain *why*.
- Mention fixture diffs explicitly in PR text when algorithm behavior changes.
- Do not force-push shared branches or amend published history unless asked.

---

## Working with OpenSpec

Spec-driven changes live under `openspec/` (may be local-only depending on ignore rules).

1. **Explore** requirements before large work (`openspec-explore`).
2. **Propose** with proposal + design + specs + tasks (`openspec-propose`).
3. **Implement** by working tasks in order (`openspec-apply-change`); keep tasks.md status honest.
4. **Archive** only when implementation and verification are done (`openspec-archive-change`).

Authoritative product specs for shipped behavior: `openspec/specs/`. Active work: `openspec/changes/<name>/`.

---

## Safety and review checklist

Before finishing a non-trivial change:

- [ ] `pnpm test` / `pnpm typecheck` (or targeted package filters) when JS/TS touched
- [ ] `go test ./...` in `apps/api` when Go touched
- [ ] No secrets in logs or committed files
- [ ] Auth: owner is still only Clerk subject; no client-supplied user id trust
- [ ] Indicator math: both languages + fixtures still agree if formulas/thresholds changed
- [ ] Worker remains single-instance semantics if ingestion/budget code changed
- [ ] Migrations not embedded into API process startup

---

## Quick “where does X live?”

| Concern | Location |
| ------- | -------- |
| HTTP errors / correlation | `apps/api/internal/httpx` |
| Auth middleware | `apps/api/internal/auth` |
| Account API | `apps/api/internal/accountapi` |
| Binance client / streams / budget | `apps/api/internal/binance` |
| Indicators (Go) | `apps/api/internal/indicators` |
| Scan results | `apps/api/internal/scanner` |
| SQL + sqlc | `apps/api/internal/store` |
| Logging / redaction | `apps/api/internal/logging` |
| Web scanner UI | `apps/web/src/components`, `hooks/useScanner.ts` |
| Web indicators (TS) | `apps/web/src/lib/indicators` |
| Account HTTP client | `apps/web/src/lib/api/accountClient.ts` |
| Market data client | `apps/web/src/lib/api/marketData.ts` |
| Telegram client | `apps/web/src/lib/api/telegramClient.ts` |
| Telegram settings page | `apps/web/src/app/settings/telegram` |
| Clerk middleware / pages | `apps/web/src/middleware.ts`, `app/sign-in`, `app/sign-up` |
| Shared types | `packages/contracts` |
| Golden vectors | `packages/fixtures/vectors` |
| Telegram delivery docs | `docs/telegram.md` |
| Production deploy (VPS) | `deploy/` (`compose.yml`, `Caddyfile`, `.env.example`, `README.md`), `apps/api/Dockerfile`, `apps/web/Dockerfile` |
| Paper engine (pure) | `apps/api/internal/papertrade` |
| Stop / trailing / OCO rules (pure) | `apps/api/internal/papertrade/trigger.go`, `oco.go` |
| Paper API handlers | `apps/api/internal/paperapi` (`orders.go`, `orderlists.go`, `deposit.go`) |
| Paper store (orders, triggers, lists, top-ups) | `apps/api/internal/store/paperstore.go`, `paperstore_triggers.go`, `paperstore_lists.go`, `paperstore_deposit.go` |
| Paper matcher / jobs (worker) | `apps/api/internal/papermatch`, `apps/api/internal/paperbus` |
| Live price feed / price store / 24h ticker | `apps/api/internal/binance/pricefeed.go`, `miniticker.go`, `apps/api/internal/prices` (`ticker.go`) |
| Market stream focus socket / parsers (worker) | `apps/api/internal/binance/focusstream.go`, `focusparse.go` |
| Market stream publisher / interest poller (worker) | `apps/api/cmd/worker/marketstream.go` |
| Market stream hub / SSE endpoint (API) | `apps/api/internal/marketstream` |
| Paper web page / client | `apps/web/src/app/paper`, `apps/web/src/lib/api/paperClient.ts` |
| Trade workspace components | `apps/web/src/components/trade` (layout, chart, book, trades, order forms, OCO, top-up) |
| Trade workspace logic (node-tested) | `apps/web/src/lib/trade` (`orderMath`, `bookModel`, `candleSeries`, `marketStream`, `marketStore`, `orderGroups`) |
| Trade workspace hooks | `apps/web/src/hooks/useMarketStream.ts`, `useMarketDataClient.ts`, `useSymbolRules.ts`, `useUniverse.ts` |
| Signals API / store | `apps/api/internal/signalapi`, `apps/api/internal/store/signalstore.go` |
| Signal detectors / sink (RVOL, Donchian, squeeze) | `apps/api/internal/signaldetect`, `apps/api/internal/scanloop/fanout.go` |
| Signals page / client | `apps/web/src/app/signals`, `apps/web/src/components/signals`, `apps/web/src/lib/api/signalsClient.ts` |
| News sources / tagger / poller | `apps/api/internal/news` |
| News API / store | `apps/api/internal/newsapi`, `apps/api/internal/store/newsstore.go` |
| Paper futures engine (pure) | `apps/api/internal/paperfutures` (`fill.go`, `margin.go`, `events.go`, `brackets.go`, `snapshot.json`) |
| Paper futures store | `apps/api/internal/store/paperfuturesstore*.go`, `futuressymbols.go` |
| Paper futures matcher / jobs (worker) | `apps/api/internal/paperfuturesmatch`, `apps/api/cmd/worker/futures.go` |
| Futures market data (fstream, exchangeInfo, brackets) | `apps/api/internal/binance/futures.go`, `futuresstream.go`, `brackets.go`, `apps/api/internal/prices/futures.go` |
| Paper futures API | `apps/api/internal/paperapi/futures.go`, `futures_dto.go` |
| Futures klines / market stream (API) | `apps/api/internal/marketdata/futures.go`, `apps/api/internal/marketstream` (`FuturesKeys`) |
| Futures focus sockets (worker) | `apps/api/cmd/worker/marketstream.go` (`futuresFocusOptions`, `focusGroup`) |
| Paper futures web | `apps/web/src/app/paper/futures`, `apps/web/src/components/futures`, `apps/web/src/lib/api/paperFuturesClient.ts`, `docs/paper-futures.md` |
| News tab / client | `apps/web/src/components/signals/NewsTab.tsx`, `apps/web/src/lib/api/newsClient.ts`, `apps/web/src/lib/news` |
| Signal bot rules / executor (worker) | `apps/api/internal/signalbot` (`signalbot.go` pure, `bot.go` I/O) |
| Signal bot store / API | `apps/api/internal/store/signalbotstore.go`, `apps/api/internal/signalbotapi` |
| Shared futures order path | `apps/api/internal/paperapi/futures_trader.go` |
| Signal bot web page / tab | `apps/web/src/app/paper/futures/bot/page.tsx`, `apps/web/src/components/futures/Bot*.tsx`, `apps/web/src/hooks/useSignalBot.ts`, `apps/web/src/lib/futures/bot.ts`, bot methods in `apps/web/src/lib/api/paperFuturesClient.ts` |
| Signal bot backtest (simulator / API / web) | `apps/api/internal/signalbot/backtest.go`, `apps/api/internal/signalbotapi/backtest.go`, `markpages.go`, `apps/web/src/components/futures/BotBacktest.tsx` |
| Admin API (allowlist, owner swap, audit, ban) | `apps/api/internal/adminapi`, `apps/api/internal/store/adminstore.go`, `migrations/00016_admin_audit_log.sql` |
| Admin web pages / client | `apps/web/src/app/admin`, `apps/web/src/components/admin` (user tabs in `components/admin/user`), `apps/web/src/lib/api/adminClient.ts`, `apps/web/src/hooks/useAdminClient.ts` |
| Admin signal trace (pure) | `apps/web/src/lib/admin/trace.ts` |
| Bot decision log (shared) | `apps/web/src/components/futures/BotDecisionLog.tsx` |

When unsure, read `apps/api/README.md` and the active OpenSpec design before inventing new patterns.
