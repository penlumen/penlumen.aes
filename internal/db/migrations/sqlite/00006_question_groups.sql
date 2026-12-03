-- Question groups: a name and a description (a passage to read, instructions,
-- a case study…) that the questions in the group answer. A group is in one
-- section; its questions stay together, in order, even when questions are
-- shuffled. Matches migrations/postgres/00006.

-- +goose Up
CREATE TABLE question_groups (
    id         TEXT PRIMARY KEY,
    section_id TEXT NOT NULL REFERENCES sections ON DELETE CASCADE,
    -- Shares the section's order with its ungrouped questions; the group's
    -- own questions are ordered by their position within it.
    position   INTEGER NOT NULL,
    title      TEXT NOT NULL,
    -- Formatted text (a little HTML; see package richtext).
    passage    TEXT NOT NULL DEFAULT ''
);
CREATE INDEX question_groups_section_idx ON question_groups (section_id);
ALTER TABLE questions ADD COLUMN group_id TEXT REFERENCES question_groups (id) ON DELETE SET NULL;

-- +goose Down
ALTER TABLE questions DROP COLUMN group_id;
DROP TABLE question_groups;
