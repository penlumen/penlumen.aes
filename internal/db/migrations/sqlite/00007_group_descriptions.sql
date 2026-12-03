-- A group's text is a description (a passage to read, instructions, a case
-- study…), not always a passage. Matches migrations/postgres/00007.

-- +goose Up
ALTER TABLE question_groups RENAME COLUMN passage TO description;

-- +goose Down
ALTER TABLE question_groups RENAME COLUMN description TO passage;
