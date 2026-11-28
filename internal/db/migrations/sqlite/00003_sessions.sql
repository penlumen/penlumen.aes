-- One session at a time: each person's latest sign-in. Signing in again
-- (on another computer, or another browser) signs out the earlier one, so
-- an exam account can't be shared. Matches migrations/postgres/00003.

-- +goose Up
CREATE TABLE sessions (
    person_uuid  TEXT PRIMARY KEY,
    session_id   TEXT NOT NULL,
    signed_in_at DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%d %H:%M:%f', 'now'))
);

-- +goose Down
DROP TABLE sessions;
