-- Monitored exams record short video clips around each alert instead of
-- photos and sound: one of the camera (with its sound) and one of the
-- screen. They go in the recordings table, which now says what each clip
-- shows: "sound" (the sound-only clips from before), "camera" or "screen".
-- Matches migrations/postgres/00008.

-- +goose Up
ALTER TABLE recordings RENAME COLUMN audio TO media;
ALTER TABLE recordings ADD COLUMN source TEXT NOT NULL DEFAULT 'sound';

-- +goose Down
ALTER TABLE recordings DROP COLUMN source;
ALTER TABLE recordings RENAME COLUMN media TO audio;
