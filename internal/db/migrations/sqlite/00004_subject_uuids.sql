-- Subjects by their id in Penlumen School, so scores still reach the right
-- subject after it's renamed there. Assessments made before this get their
-- subject's id at the next sync, matched by name. Matches
-- migrations/postgres/00004.

-- +goose Up
-- {"Mathematics": "<subject uuid>", ...}: each subject's id in this class.
ALTER TABLE classes ADD COLUMN subject_uuids TEXT NOT NULL DEFAULT '{}';
-- Empty until known (classes added in Exams, or not synced yet).
ALTER TABLE assessments ADD COLUMN subject_uuid TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE assessments DROP COLUMN subject_uuid;
ALTER TABLE classes DROP COLUMN subject_uuids;
