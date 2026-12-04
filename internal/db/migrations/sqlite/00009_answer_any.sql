-- "Answer any N": a section can ask students to answer only some of its
-- questions (say any 4 of 7 theory questions). NULL means answer all. The
-- total counts the section's N highest-marked questions, and a student's
-- score their N best-marked answers. Matches migrations/postgres/00009.

-- +goose Up
ALTER TABLE sections ADD COLUMN answer_count INTEGER;

-- +goose Down
ALTER TABLE sections DROP COLUMN answer_count;
