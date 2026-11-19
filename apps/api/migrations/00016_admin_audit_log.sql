-- +goose Up
-- +goose StatementBegin

-- One row per admin write, inserted before the write runs, so no admin change is left
-- unattributed. The outcome is the response status in the access log. Holds Clerk ids only,
-- never emails or tokens.
CREATE TABLE admin_audit_log (
    id         BIGSERIAL   PRIMARY KEY,
    actor      TEXT        NOT NULL,
    target     TEXT        NOT NULL,
    action     TEXT        NOT NULL,
    method     TEXT        NOT NULL,
    path       TEXT        NOT NULL,
    request    JSONB       NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX admin_audit_log_target_idx ON admin_audit_log (target, id DESC);

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS admin_audit_log;
-- +goose StatementEnd
