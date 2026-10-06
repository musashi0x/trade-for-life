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
- Exchanges other than Binance spot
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
| **Redis** | kline cache, weight budget, alert dedupe TTLs, SSE fan-out |

- SQL: **sqlc** generates `internal/store/dbgen` — **never hand-edit generated code**. Edit `internal/store/queries/*.sql` then `sqlc generate`.
- Migrations: **goose** under `migrations/`; apply only via `cmd/migrate`.

### Logging (`apps/api`)

- Single-line **JSON** to stdout via `log/slog` (`time`, `level`, `msg`, `service`).
- **Redact** Authorization, session tokens, and connection strings before logging.
- Correlation: `request_id` on requests; scan cycles use cycle identifiers.
- Prefer one **cycle summary** line (numeric fields as JSON numbers) over per-symbol info spam.
- `error` = needs a human; `warn` = handled degradation.

### Web (`apps/web`)

- Next.js **App Router**, TypeScript strict, Vitest for unit tests.
- Domain/API types: prefer **`@trade-for-life/contracts`** over duplicating shapes.
- Client modules that call the API should stay free of React/Clerk where possible (inject `getToken`).
- Anonymous mode may use localStorage; signed-in state is server-owned (migration path on first sign-in).

### Telegram delivery (`apps/api/internal/telegram`)

Telegram is a first-class delivery channel for cross+confirm alerts. The architecture is split across four packages:

- **`apps/api/internal/crossover`** — pure-function detector that watches the (EMA7, EMA25) pair for a cross held across two consecutive closed candles (the "confirmation candle"). Emits a `CROSSOVER_CONFIRMED` event on the Redis pub/sub channel `tfl.alerts.cross` only for timeframes `1h`, `4h`, `1d`. State persists in Redis under `tfl:cross:state:<symbol>:<timeframe>` with a 30-day TTL.
- **`apps/api/internal/telegram`** — `Client` (Bot API HTTP wrapper, honours 429 Retry-After as `*ErrRateLimited`), `Bot` (the /start &lt;token&gt; link flow), `MessageFormatter` (renders the Vietnamese text per the spec), `Dispatcher` (consumes the event stream, joins to delivery targets via Postgres, applies per-user SETNX dedupe at `tfl:tg:sent:<user>:<event_id>`, rate-limits at 25 msg/s global + 1 msg/s per chat).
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

Simulated Binance spot trading per Clerk user, gated by `PAPER_TRADING_ENABLED` (default `false`; off means `/v1/paper` is not mounted and the worker builds neither the price feed nor the matcher).

- **`internal/papertrade`** — pure engine, no I/O: validation against Binance filters, placement, strict trade-through triggering, fees, locks, average cost, PnL, equity. All amounts are `shopspring/decimal` rounded to 18 places; persist the exact `FillPlan.Fee` and `RestPlan.LockAmount` it returns and never recompute them.
- **Price feed** — the worker holds one `!miniTicker@arr` connection (`internal/binance/pricefeed.go`) and writes last prices to Redis hash `tfl:px` (`price|eventTimeMs`) plus `tfl:px:last`; `internal/prices` reads them. `/readyz` reports `price_feed` as degraded (still 200) when stale.
- **Store** — `internal/store` `PaperStore`. Every mutation locks the `paper_accounts` row `FOR UPDATE` first and writes its `paper_activity` row in the same transaction; order status changes are conditional on `status='NEW'`. Rows carry an `epoch`; reset bumps it instead of deleting history.
- **Matcher** — worker keeps an in-memory index of open limit orders, updated from Redis channel `tfl.paper.orders` and fully reloaded every 60s; fills go through the store, never from the read loop.
- **Money in SQL** is `NUMERIC(38,18)` mapped to `decimal.Decimal` by an sqlc override; money in JSON and `packages/contracts` is decimal strings.

Env vars (`internal/config/config.go`): `PAPER_TRADING_ENABLED`, `PAPER_STARTING_BALANCE` (10000), `PAPER_MAKER_FEE` / `PAPER_TAKER_FEE` (0.001, a fraction), `PAPER_SLIPPAGE_BPS` (5), `PAPER_PRICE_STALE_AFTER` (10s), `PAPER_MAX_OPEN_ORDERS` (50).

Endpoints (all under `/v1/paper`, Clerk-gated): `GET /account`, `POST /account/reset`, `POST /orders`, `GET /orders`, `DELETE /orders/:id`, `GET /fills`, `GET /activity?after=`, `GET /equity`.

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
  The public kline WebSocket (`lib/binance/klineStream.ts`) is the only direct Binance connection the
  web app still holds, and it stays only until the API exposes server-side candle-close fan-out.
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
| Paper engine (pure) | `apps/api/internal/papertrade` |
| Paper API handlers | `apps/api/internal/paperapi` |
| Paper matcher / jobs (worker) | `apps/api/internal/papermatch`, `apps/api/internal/paperbus` |
| Live price feed / price store | `apps/api/internal/binance/pricefeed.go`, `apps/api/internal/prices` |
| Paper web page / client | `apps/web/src/app/paper`, `apps/web/src/lib/api/paperClient.ts` |

When unsure, read `apps/api/README.md` and the active OpenSpec design before inventing new patterns.
