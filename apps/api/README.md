# trade-for-life API

Go service backing the scanner: market-data ingestion, server-side scanning, alert
evaluation, and the authenticated HTTP API.

## Binaries

| Command        | Role                                                                       |
| -------------- | -------------------------------------------------------------------------- |
| `cmd/api`      | HTTP API. Stateless, scales horizontally.                                  |
| `cmd/worker`   | Ingestion, scan loop, alert evaluation. **Single instance by design.**     |
| `cmd/migrate`  | Applies migrations. Run as an explicit deploy step, never at API startup.  |

The worker is single-instance because it holds the Binance WebSocket connections and owns
the shared request-weight budget. Binance limits are per-IP, so a second worker would
double upstream load against one budget.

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

| Variable       | Required | Default       | Notes                                    |
| -------------- | -------- | ------------- | ---------------------------------------- |
| `DATABASE_URL` | yes      | —             | Postgres connection string.              |
| `REDIS_URL`    | yes      | —             | Redis connection string.                 |
| `PORT`         | no       | `8080`        | Injected by the platform.                |
| `LOG_LEVEL`    | no       | `info`        | `debug`, `info`, `warn`, `error`.        |
| `APP_ENV`      | no       | `development` | `development` or `production`.           |

Missing or invalid variables are all reported together at startup, so a misconfigured
deployment fails once with a complete message rather than one variable at a time.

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
