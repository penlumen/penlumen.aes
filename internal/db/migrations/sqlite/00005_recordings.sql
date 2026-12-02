-- Sound recorded on the student's computer when talking or noise is heard
-- in a monitored exam. Deleted with the other evidence: when the scores go
-- to Penlumen School, when staff delete it, or 30 days after the exam
-- closes (store.Purge). Matches migrations/postgres/00005.

-- +goose Up
CREATE TABLE recordings (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    attempt_id TEXT NOT NULL REFERENCES attempts ON DELETE CASCADE,
    reason     TEXT NOT NULL,
    mime       TEXT NOT NULL,
    audio      BLOB NOT NULL,
    taken_at   DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%d %H:%M:%f', 'now'))
);
CREATE INDEX recordings_attempt_idx ON recordings (attempt_id, taken_at);

-- +goose Down
DROP TABLE recordings;
