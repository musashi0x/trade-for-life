# Trade-for-Life

Screener for the Binance USDT spot market: multi-EMA ribbon trends across timeframes, with
watchlists, alerts, Telegram delivery, and paper trading. It never places real trades or
accepts exchange API keys.

- `apps/api` — Go API, worker, and Telegram dispatcher (Postgres, Redis, Clerk)
- `apps/web` — Next.js app
- `packages/contracts` — shared TypeScript types
- `packages/fixtures` — golden vectors the Go and TypeScript indicators must both match

## Requirements

Node.js 22, pnpm 10, Go 1.26, Docker.

## Quick start

```bash
pnpm install
docker compose up -d
cp apps/api/.env.example apps/api/.env
cp apps/web/.env.example apps/web/.env
```

Run the migrations once, then start the web app (`:3000`) and API (`:8080`):

```bash
cd apps/api && set -a && . ./.env && set +a && go run ./cmd/migrate && cd ../..
pnpm dev
```

For live market data, run the worker in another terminal:

```bash
cd apps/api && set -a && . ./.env && set +a && go run ./cmd/worker
```

## Commands

```bash
pnpm test        # TypeScript tests
pnpm typecheck
pnpm lint
cd apps/api && go test ./...
```

## Docs

- [`deploy/README.md`](deploy/README.md) — production deploy on a VPS
- [`apps/api/README.md`](apps/api/README.md) — configuration, endpoints, feature flags
- [`docs/telegram.md`](docs/telegram.md) — Telegram alerts
- [`packages/fixtures/README.md`](packages/fixtures/README.md) — fixture rules
- [`AGENTS.md`](AGENTS.md) — conventions for AI coding agents
