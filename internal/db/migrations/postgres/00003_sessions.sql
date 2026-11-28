-- One session at a time: each person's latest sign-in. Signing in again
-- (on another computer, or another browser) signs out the earlier one, so
-- an exam account can't be shared. Matches migrations/sqlite/00003.

-- +goose Up
CREATE TABLE sessions (
    person_uuid  text PRIMARY KEY,
    session_id   text NOT NULL,
    signed_in_at timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE sessions;
