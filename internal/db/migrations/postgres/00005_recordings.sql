-- Sound recorded on the student's computer when talking or noise is heard
-- in a monitored exam. Deleted with the other evidence: when the scores go
-- to Penlumen School, when staff delete it, or 30 days after the exam
-- closes (store.Purge). Matches migrations/sqlite/00005.

-- +goose Up
CREATE TABLE recordings (
    id         bigserial PRIMARY KEY,
    attempt_id uuid NOT NULL REFERENCES attempts ON DELETE CASCADE,
    reason     text NOT NULL,
    -- audio/webm, audio/ogg or audio/mp4, as the browser recorded it.
    mime       text NOT NULL,
    audio      bytea NOT NULL,
    taken_at   timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX recordings_attempt_idx ON recordings (attempt_id, taken_at);

-- +goose Down
DROP TABLE recordings;
