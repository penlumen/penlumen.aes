-- "Answer any N" for a question group too (say any 2 of a comprehension's 4
-- questions). NULL means answer all. The group counts its N highest-marked
-- questions towards the total, and a student's N best-marked answers in it;
-- a section's own "answer any" then applies on top. Matches
-- migrations/postgres/00010.

-- +goose Up
ALTER TABLE question_groups ADD COLUMN answer_count INTEGER;

-- +goose Down
ALTER TABLE question_groups DROP COLUMN answer_count;
