# Telegram alerts

Telegram is a first-class delivery channel for cross+confirm EMA alerts.
This page covers the user-facing flow and the operator's rollout checklist.

## What the user sees

Telegram alerts are **watchlist-only**: a confirmed cross reaches a user's chat
only when the symbol is on that user's watchlist and the event direction
matches the row's direction preference. Symbols off the watchlist never alert.

The web app has a settings page at `/settings/telegram`. It originally shipped
with three sections; section 2 is now hidden:

1. **Liên kết tài khoản** — a "Liên kết ngay" button opens the bot's deep link in
   a new tab. The user taps Start in Telegram, and the page polls every 3s;
   it flips to "Đã liên kết" with a masked chat id (`...4521`) when the link
   completes. A "Huỷ liên kết" button drops the link; future alerts stop.

2. **Cặp tắt thông báo chung** — a multiselect over the Binance USDT spot
   universe. Symbols here do not get the GENERAL_CROSSOVER stream (the 1H /
   4H / 1D cross+confirm alerts). Watchlist alerts ignore the opt-out list
   because the user explicitly flagged the symbol. The cap is 500 symbols.
   **Retired:** Telegram alerts are now watchlist-only (see below), so the
   dispatcher no longer reads this list and the section is hidden.

3. **Hướng cho watchlist** — every watchlist row has a direction selector:
   `Cả hai` (default), `Chỉ TĂNG`, or `Chỉ GIẢM`. The dispatcher uses this
   to filter the WATCHLIST_CROSSOVER stream per user.

### Revoke and re-link

"Huỷ liên kết" is not permanent. The `telegram_link` row survives a revoke —
`revoked_at` is stamped and the dispatcher's target join skips the user, but
`chat_id` and the link history stay. Pressing "Liên kết ngay" again mints a
fresh token, and completing `/start` on that token re-activates the same row:
the consume writes the new `chat_id`, stamps `linked_at`, and clears
`revoked_at` in one statement. The user can re-link to a different Telegram
account than before; the new `chat_id` replaces the old one.

Revoking also deletes the outstanding link token from Redis, so a deep link
opened moments before the revoke cannot complete afterwards. Minting a second
token invalidates the first for the same reason — only one token per user is
live at a time, and an abandoned link reports "Liên kết đã hết hạn" rather
than silently linking later.

A typical Vietnamese alert looks like:

```
🔔 CẢNH BÁO EMA 7×25 — KHUNG 4H

Cặp: BTCUSDT
Giá (nến xác nhận): 67,432.10
24h: +2.3%
Xu hướng: TĂNG
Đã có nến xác nhận ở khung 4H

Nến cross: 20/08/2026 12:00 ICT
Nến xác nhận: 20/08/2026 16:00 ICT
Chart Binance: https://www.binance.com/vi/trade/BTC_USDT?type=spot&interval=4h
```

A confirm the detector recovered from the last 48 hours (producer was off,
worker gap) adds a banner so the user can tell it apart from a live close:

```
⚠️ DẤU HIỆU CŨ — bot bắt lại tín hiệu đã xác nhận trước đó
```

The marker "Đã có nến xác nhận ở khung X" is the user-facing version of the
spec's confirmation-candle rule: the price in the message is the close of
the candle that **confirmed** the cross, not the candle where the cross was
first visible. A cross that appears for the first time on the latest closed
candle does not fire — the single-candle-fakeout filter rejects it.

### Managing paper futures positions from chat

With `PAPER_FUTURES_ENABLED` on in the dispatcher, a linked private chat can
change its paper futures positions (simulated only; nothing reaches Binance):

| Command | Does |
| --- | --- |
| `/close SYMBOL [PERCENT]` | Reduce-only market close of the whole position, or a share of it |
| `/sl SYMBOL PRICE\|off`, `/tp SYMBOL PRICE\|off` | Place, move or cancel the `closePosition` stop-loss / take-profit on mark price |
| `/long SYMBOL MARGIN [LEVERAGE]`, `/short …` | Market open of margin × leverage / last on a symbol with no position and no open orders |

`/positions` also shows "close 25% / 50% / 100%" buttons under each position.

No command trades by itself. Each one replies with a preview and **Xác nhận /
Huỷ** buttons. The action waits in Redis at `tfl:tg:pending:<token>` for 2
minutes, and Confirm takes it with `GETDEL`, so a second press, a redelivered
update after a restart, or a late press places nothing. On Confirm the bot
checks again that the chat is still linked to the same user and that the
position is the one the preview showed. Orders carry the client order id
`tg-<token>-c|s|t|o`.

On a signal-bot position, `/sl` and `/tp` only move or cancel the bot's own
exit orders, never adding an order without the `bot-` prefix, so the bot keeps
managing the position. `/close` works on any position; the bot's close notice
reports it as manual.

An admin ban unlinks the chat, so a banned user cannot keep trading here.

## How it works (architecture)

```
+-----------------+      tfl.alerts.cross       +-------------------+
| cmd/worker      |  ─────────────────────────▶ | cmd/telegram-     |
| internal/       |                             |   dispatcher      |
|   crossover     |                             |   (single         |
| (cross+confirm  |                             |    instance)      |
|  detector)      |                             |                   |
+-----------------+                             +---------+---------+
                                                          │
                                              SETNX dedupe │
                                              per-user    │
                                                          ▼
                                              +-------------------+
                                              |  Telegram Bot API  |
                                              |  (per-user send)   |
                                              +-------------------+
```

The detector runs inside the worker's scan loop, riding on the candle series
the classifier already loaded: `scanloop` hands every `(symbol, timeframe)`
series to a `CrossSink`, and `crossover.Publisher` is the implementation that
runs the detector and publishes confirmed crosses. Only `1h`, `4h`, and `1d`
are handed over. The dispatcher subscribes to that channel, joins the event to
the user's link + watchlist + direction state in Postgres, applies a per-user
`SETNX` dedupe (`tfl:tg:sent:<user>:<event_id>` with 24h TTL), formats the
message, and POSTs to the Bot API.

The loop evaluates a symbol on its cycle timer *and* again whenever a candle
closes on it, so the same closed candle reaches the detector many times. The
detector is idempotent per candle: it records the open time of the candle it
last evaluated in its Redis state and returns early on a repeat. Without that
guard, the second evaluation of a candle holding a pending cross would confirm
the cross on the cross candle itself, which is exactly what the confirmation
rule exists to prevent.

When Redis has no state — the producer was just enabled, or the worker was
down long enough that the marker is stale — the detector walks every closed
candle inside a 48-hour window of the latest open time and emits each confirm
it finds. That is how a COMPUSDT cross that already confirmed a few hours ago
still reaches Telegram instead of vanishing behind the two-candle live view.
Confirms older than 48 hours are not replayed.

Producer failures are never fatal to the scan. A detector error or a failed
publish is logged and counted in the per-cycle summary; the symbol's screener
row is persisted either way. Redis pub/sub has no persistence, so a confirmed
cross published while the dispatcher is down is lost rather than queued — the
detector's state has already advanced past that confirm candle.

The dispatcher is single-instance by design. A second instance would
double-send until a cluster-wide token bucket is added; that's a follow-up.

## Rate limiting

Two layers:

- **Global** — process-local token bucket at `TELEGRAM_DISPATCH_RATE_PER_SEC`
  (default 25 msg/s, well under Telegram's 30/s global limit).
- **Per-chat** — 1 msg/s per chat id.

On Telegram `429`, the dispatcher honours the `Retry-After` header and
re-queues the event. The dedupe key is set **before** the rate-limit wait,
so a retry never re-calls SETNX.

## Rollout

The binary is shipped with `TELEGRAM_ENABLED=false` by default. The rollout
sequence is:

0. **Producer.** The worker's detector is gated by `CROSSOVER_ENABLED`
   (default `false`), separate from `TELEGRAM_ENABLED`. Turn the producer on
   first and leave the dispatcher off: the detector accumulates state and
   reports its cycle counts while nobody is messaged, which is how you verify
   the detection rate against the live market before any user gets a
   notification. The worker logs `crossover producer enabled` (or `disabled`)
   at startup, so the wire is confirmable from the logs alone.

   **First cycle after enablement is a catch-up.** Empty Redis state makes
   the detector walk the last 48 hours of closed candles and publish every
   confirm in that window (the same `CROSSOVER_CONFIRMED` event the live path
   uses, so per-user SETNX still dedupes). Watch `crosses_confirmed` on
   `telegram.cross.cycle` — it will be non-zero if the market actually
   confirmed crosses recently. A cross that is only *pending* on the latest
   candle still waits for the next close, same as before. Confirms older
   than 48 hours stay silent.

1. **Bot registration (out of band).** Create the bot via BotFather, capture
   the token and the @handle. Do not commit either to source control.

2. **Enable.** In `deploy/.env` on the VPS ([deploy/README.md](../deploy/README.md)),
   set `TELEGRAM_BOT_TOKEN`, `TELEGRAM_BOT_USERNAME`, `TELEGRAM_ENABLED=true`
   and `COMPOSE_PROFILES=telegram`, then run
   `docker compose -f deploy/compose.yml up -d`. The profile is what creates
   the dispatcher container; the API picks up the link endpoints on the same
   `up`. The dispatcher logs `telegram.disabled` and exits 0 if the token is
   empty.

3. **Smoke test.** Link a personal account via `/settings/telegram`. Watch
   `docker compose -f deploy/compose.yml logs -f telegram-dispatcher` for a
   `telegram.dispatch.sent` line and a message in the personal chat.

4. **Monitor.** Watch the
   producer's `telegram.cross.cycle` line, one per evaluated timeframe per
   scan cycle, for `symbols_scanned`, `crosses_detected`, `crosses_confirmed`,
   and `publish_failures` — a non-zero `publish_failures` means alerts were
   lost. Then monitor the consumer's
   `telegram.dispatch.cycle` line for the per-event outcome counts:
   `sent`, `skipped_opt_out`, `skipped_direction`, `skipped_dedup`,
   `skipped_revoked`, `failed`.

5. **Roll back if needed.** Set `TELEGRAM_ENABLED=false`, drop `telegram`
   from `COMPOSE_PROFILES` (the dispatcher exits 0 with the flag off, so it
   would otherwise restart once a minute), then run
   `docker compose -f deploy/compose.yml --profile telegram rm -sf telegram-dispatcher`
   and `docker compose -f deploy/compose.yml up -d`. The link endpoints return
   503; the in-app feed and the scan cycle are unaffected. To stop the producer too, set
   `CROSSOVER_ENABLED=false` and run
   `docker compose -f deploy/compose.yml up -d --no-deps worker`: the scan loop falls back
   to its no-op sink. Detector state stays in Redis under its 30-day TTL, so a
   re-enable inside that window rehydrates any pending crosses.

## Operational queries

```sql
-- How many users have linked their Telegram account?
SELECT COUNT(*) FROM telegram_link
WHERE chat_id IS NOT NULL AND revoked_at IS NULL;

-- What is the most common opt-out symbol?
SELECT symbol, COUNT(*) AS muted_by
FROM telegram_opt_out
GROUP BY symbol
ORDER BY muted_by DESC
LIMIT 10;

-- Stuck links: a row that is both linked and revoked is normal after a
-- revoke, and clears on the next successful /start. A row still in this
-- state long after the user says they re-linked means the consume never
-- matched — check that the token they used is the one on the row.
SELECT clerk_user_id, chat_id, linked_at, revoked_at
FROM telegram_link
WHERE chat_id IS NOT NULL AND revoked_at IS NOT NULL;

-- Which users have set a per-symbol direction other than BOTH?
SELECT clerk_user_id, symbol, direction
FROM telegram_watchlist_direction
WHERE direction != 'BOTH';
```

```bash
# How many dedupe keys are live (one per delivered alert in the last 24h)?
redis-cli -u $REDIS_URL --scan --pattern 'tfl:tg:sent:*' | wc -l

# Clear a stuck dedupe key so a re-run can send the alert again.
redis-cli -u $REDIS_URL DEL tfl:tg:sent:user_abc:sha256:...
```

## Testing against the local stack

The integration tests (`go test -tags=integration ./internal/...` from
`apps/api`) run against the docker-compose Postgres and Redis. They call the
dispatcher's `handleEvent` directly rather than publishing to
`tfl.alerts.cross`, and that is deliberate: Redis pub/sub is not scoped to a
database, so a `telegram-dispatcher` process running on the same machine
subscribes to the same channel, wins the per-user dedupe SETNX, and delivers a
**real** Telegram message to every account linked in the local database. If
you are writing a test that must exercise the pub/sub decode path, use
miniredis (see `dispatcher_test.go`), not the shared local Redis.
