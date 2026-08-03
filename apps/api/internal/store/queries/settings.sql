-- Queries backing per-account scanner settings.
--
-- Every one of these is scoped by clerk_user_id in the statement itself rather than by the
-- caller remembering to filter. A query that could return another account's row is one
-- forgotten WHERE clause away from being a data leak, so the constraint lives here.

-- name: GetUserSettings :one
SELECT * FROM user_settings WHERE clerk_user_id = $1;

-- Insert-or-replace: settings are a single document per account, so a partial update is
-- expressed by the caller reading, merging, and writing the whole row. That keeps the
-- database from having to encode which subsets are valid together.
-- name: UpsertUserSettings :one
INSERT INTO user_settings (
    clerk_user_id, ema_periods, formation_window, touch_threshold,
    enabled_timeframes, min_aligned_timeframes, anchor_timeframe,
    cross_alert_timeframes, min_quote_volume_24h, alerts_watchlist_only,
    alert_cooldown_ms, muted, notifications_enabled, updated_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, NOW())
ON CONFLICT (clerk_user_id) DO UPDATE SET
    ema_periods            = EXCLUDED.ema_periods,
    formation_window       = EXCLUDED.formation_window,
    touch_threshold        = EXCLUDED.touch_threshold,
    enabled_timeframes     = EXCLUDED.enabled_timeframes,
    min_aligned_timeframes = EXCLUDED.min_aligned_timeframes,
    anchor_timeframe       = EXCLUDED.anchor_timeframe,
    cross_alert_timeframes = EXCLUDED.cross_alert_timeframes,
    min_quote_volume_24h   = EXCLUDED.min_quote_volume_24h,
    alerts_watchlist_only  = EXCLUDED.alerts_watchlist_only,
    alert_cooldown_ms      = EXCLUDED.alert_cooldown_ms,
    muted                  = EXCLUDED.muted,
    notifications_enabled  = EXCLUDED.notifications_enabled,
    updated_at             = NOW()
RETURNING *;

-- Used by the first-sign-in migration to tell "never saved anything" from "saved and then
-- cleared", which the prompt must not conflate.
-- name: HasUserSettings :one
SELECT EXISTS (SELECT 1 FROM user_settings WHERE clerk_user_id = $1);
