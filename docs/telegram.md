# Telegram alerts

Telegram is a first-class delivery channel for cross+confirm EMA alerts.
This page covers the user-facing flow and the operator's rollout checklist.

## What the user sees

The web app has a settings page at `/settings/telegram` with three sections:

1. **Liên kết tài khoản** — a "Liên kết ngay" button opens the bot's deep link in
   a new tab. The user taps Start in Telegram, and the page polls every 3s;
   it flips to "Đã liên kết" with a masked chat id (`...4521`) when the link
   completes. A "Huỷ liên kết" button drops the link; future alerts stop.

2. **Cặp tắt thông báo chung** — a multiselect over the Binance USDT spot
   universe. Symbols here do not get the GENERAL_CROSSOVER stream (the 1H /
   4H / 1D cross+confirm alerts). Watchlist alerts ignore the opt-out list
   because the user explicitly flagged the symbol. The cap is 500 symbols.

3. **Hướng cho watchlist** — every watchlist row has a direction selector:
   `Cả hai` (default), `Chỉ TĂNG`, or `Chỉ GIẢM`. The dispatcher uses this
   to filter the WATCHLIST_CROSSOVER stream per user.

A typical Vietnamese alert looks like:

```
🔔 CẢNH BÁO EMA 7×25 — KHUNG 4H

Cặp: BTCUSDT
Giá (nến xác nhận): 67,432.10
24h: +2.3%
Xu hướng: TĂNG
Đã có nến xác nhận ở khung 4H
```

The marker "Đã có nến xác nhận ở khung X" is the user-facing version of the
spec's confirmation-candle rule: the price in the message is the close of
the candle that **confirmed** the cross, not the candle where the cross was
first visible. A cross that appears for the first time on the latest closed
candle does not fire — the single-candle-fakeout filter rejects it.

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

The detector runs in `cmd/worker` and emits one event per confirmed cross
into Redis pub/sub. The dispatcher subscribes to that channel, joins the
event to the user's link + opt-out + direction state in Postgres, applies
a per-user `SETNX` dedupe (`tfl:tg:sent:<user>:<event_id>` with 24h TTL),
formats the message, and POSTs to the Bot API.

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

1. **Bot registration (out of band).** Create the bot via BotFather, capture
   the token and the @handle. Do not commit either to source control.

2. **Staging.** Set `TELEGRAM_BOT_TOKEN`, `TELEGRAM_BOT_USERNAME`, and
   `TELEGRAM_ENABLED=true` in Railway for the staging environment. The
   dispatcher logs `telegram.disabled` and exits 0 if the token is empty.

3. **Smoke test.** Link a personal account via the staging `/settings/telegram`
   page. Watch for a `telegram.dispatch.sent` log line and a message in the
   personal chat.

4. **Production.** Same env vars in the prod Railway service. Monitor the
   `telegram.dispatch.cycle` line for the per-event outcome counts:
   `sent`, `skipped_opt_out`, `skipped_direction`, `skipped_dedup`,
   `skipped_revoked`, `failed`.

5. **Roll back if needed.** Set `TELEGRAM_ENABLED=false` and redeploy. The
   dispatcher exits 0; the link endpoints return 503; the in-app feed and
   the scan cycle are unaffected.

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
