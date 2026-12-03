-- Question groups: a name and a description (a passage to read, instructions,
-- a case study…) that the questions in the group answer. A group is in one
-- section; its questions stay together, in order, even when questions are
-- shuffled. Matches migrations/sqlite/00006.

-- +goose Up
CREATE TABLE question_groups (
    id         uuid PRIMARY KEY,
    section_id uuid NOT NULL REFERENCES sections ON DELETE CASCADE,
    -- Shares the section's order with its ungrouped questions; the group's
    -- own questions are ordered by their position within it.
    position   integer NOT NULL,
    title      text NOT NULL,
    -- Formatted text (a little HTML; see package richtext).
    passage    text NOT NULL DEFAULT ''
);
CREATE INDEX question_groups_section_idx ON question_groups (section_id);
ALTER TABLE questions ADD COLUMN group_id uuid REFERENCES question_groups ON DELETE SET NULL;

-- +goose Down
ALTER TABLE questions DROP COLUMN group_id;
DROP TABLE question_groups;
