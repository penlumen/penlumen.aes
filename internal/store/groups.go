package store

import (
	"context"
	"database/sql"
	"errors"
)

// Group is a set of questions that go together: a name and a description (a
// passage to read, instructions, a case study…) they share. It sits in one
// section, in the section's order with its ungrouped questions.
type Group struct {
	ID          string
	Kind        string // objective or theory (its section's kind)
	Position    int
	Title       string
	Description string // formatted text
	// Answer is how many of its questions students answer ("answer any
	// 2"); 0 means all of them.
	Answer int
}

func (g Group) IsTheory() bool { return g.Kind == "theory" }

// Groups lists an assessment's question groups, in order.
func (s *Store) Groups(ctx context.Context, assessmentID string) ([]Group, error) {
	rows, err := s.c().query(ctx, `
		SELECT g.id, s.kind, g.position, g.title, g.description, coalesce(g.answer_count, 0)
		FROM question_groups g JOIN sections s ON s.id = g.section_id
		WHERE s.assessment_id = $1
		ORDER BY s.position, g.position`, assessmentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Group
	for rows.Next() {
		var g Group
		if err := rows.Scan(&g.ID, &g.Kind, &g.Position, &g.Title, &g.Description, &g.Answer); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// Group finds one of an assessment's groups.
func (s *Store) Group(ctx context.Context, assessmentID, groupID string) (Group, error) {
	gs, err := s.Groups(ctx, assessmentID)
	if err != nil {
		return Group{}, err
	}
	for _, g := range gs {
		if g.ID == groupID {
			return g, nil
		}
	}
	return Group{}, ErrNotFound
}

// nextPosition is after everything in the section: its ungrouped questions
// and groups share one order.
const nextPosition = `coalesce((SELECT max(p) FROM (
		SELECT max(position) AS p FROM questions WHERE section_id = s.id AND group_id IS NULL
		UNION ALL SELECT max(position) FROM question_groups WHERE section_id = s.id) AS t), 0) + 1`

// AddGroup adds a group at the end of its section (g.Kind). Only drafts
// change. It returns the group's id.
func (s *Store) AddGroup(ctx context.Context, assessmentID string, g Group) (string, error) {
	id := newID()
	n, err := s.c().exec(ctx, `
		INSERT INTO question_groups (id, section_id, position, title, description)
		SELECT $2, s.id, `+nextPosition+`, $3, $4
		FROM sections s JOIN assessments a ON a.id = s.assessment_id
		WHERE s.assessment_id = $1 AND s.kind = $5 AND a.status = 'draft'
		ORDER BY s.position LIMIT 1`,
		assessmentID, id, g.Title, g.Description, kindOr(g.Kind))
	if err != nil {
		return "", err
	}
	if n == 0 {
		return "", ErrStatus
	}
	return id, nil
}

// UpdateGroup saves a group's name and description: freely in a draft, and
// as a correction after that, until the scores are sent.
func (s *Store) UpdateGroup(ctx context.Context, assessmentID string, g Group) error {
	n, err := s.c().exec(ctx, `
		UPDATE question_groups SET title = $3, description = $4
		WHERE id = $2 AND section_id IN (
			SELECT s.id FROM sections s JOIN assessments a ON a.id = s.assessment_id
			WHERE a.id = $1 AND a.status IN ('draft', 'scheduled', 'closed'))`,
		assessmentID, g.ID, g.Title, g.Description)
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrStatus
	}
	return nil
}

// DeleteGroup removes a group. With withQuestions its questions go too;
// otherwise they stay, as ordinary questions at the end of the section.
// Only drafts change.
func (s *Store) DeleteGroup(ctx context.Context, assessmentID, groupID string, withQuestions bool) error {
	tx, c, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var sectionID string
	err = c.row(ctx, `
		SELECT g.section_id FROM question_groups g
		JOIN sections s ON s.id = g.section_id JOIN assessments a ON a.id = s.assessment_id
		WHERE g.id = $2 AND a.id = $1 AND a.status = 'draft'`, assessmentID, groupID).Scan(&sectionID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrStatus
	}
	if err != nil {
		return err
	}
	if withQuestions {
		if _, err := c.exec(ctx, `DELETE FROM questions WHERE group_id = $1`, groupID); err != nil {
			return err
		}
	} else {
		// Its questions, in order, after everything else in the section.
		var next int
		if err := c.row(ctx, `SELECT `+nextPositionFor+``, sectionID).Scan(&next); err != nil {
			return err
		}
		rows, err := c.query(ctx, `SELECT id FROM questions WHERE group_id = $1 ORDER BY position`, groupID)
		if err != nil {
			return err
		}
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			ids = append(ids, id)
		}
		rows.Close()
		for i, id := range ids {
			if _, err := c.exec(ctx, `UPDATE questions SET group_id = NULL, position = $2 WHERE id = $1`, id, next+i); err != nil {
				return err
			}
		}
	}
	if _, err := c.exec(ctx, `DELETE FROM question_groups WHERE id = $1`, groupID); err != nil {
		return err
	}
	return tx.Commit()
}

// nextPositionFor is nextPosition for the section $1.
const nextPositionFor = `coalesce((SELECT max(p) FROM (
		SELECT max(position) AS p FROM questions WHERE section_id = $1 AND group_id IS NULL
		UNION ALL SELECT max(position) FROM question_groups WHERE section_id = $1) AS t), 0) + 1`

// MoveQuestion puts a question in one of its section's groups (at the
// group's end), or with groupID "" out of any group (at the end of the
// section). Only drafts change.
func (s *Store) MoveQuestion(ctx context.Context, assessmentID, questionID, groupID string) error {
	var n int64
	var err error
	if groupID == "" {
		n, err = s.c().exec(ctx, `
			UPDATE questions SET group_id = NULL, position = coalesce((SELECT max(p) FROM (
				SELECT max(q2.position) AS p FROM questions q2 WHERE q2.section_id = questions.section_id AND q2.group_id IS NULL
				UNION ALL SELECT max(g.position) FROM question_groups g WHERE g.section_id = questions.section_id) AS t), 0) + 1
			WHERE id = $2 AND group_id IS NOT NULL AND section_id IN (
				SELECT s.id FROM sections s JOIN assessments a ON a.id = s.assessment_id
				WHERE a.id = $1 AND a.status = 'draft')`, assessmentID, questionID)
	} else {
		n, err = s.c().exec(ctx, `
			UPDATE questions SET group_id = $3,
				position = coalesce((SELECT max(q2.position) FROM questions q2 WHERE q2.group_id = $3), 0) + 1
			WHERE id = $2 AND section_id IN (
				SELECT s.id FROM sections s JOIN assessments a ON a.id = s.assessment_id
				WHERE a.id = $1 AND a.status = 'draft')
			  AND section_id = (SELECT g.section_id FROM question_groups g WHERE g.id = $3)`,
			assessmentID, questionID, groupID)
	}
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrStatus
	}
	return nil
}

// SetGroupAnswer sets how many of a group's questions students answer (0:
// all) and works out again the scores of everyone who has finished. Allowed
// until the scores are sent.
func (s *Store) SetGroupAnswer(ctx context.Context, assessmentID, groupID string, n int) error {
	tx, c, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	count := sql.NullInt64{Int64: int64(n), Valid: n > 0}
	res, err := c.exec(ctx, `UPDATE question_groups SET answer_count = $3
		WHERE id = $2 AND section_id IN (
			SELECT s.id FROM sections s JOIN assessments a ON a.id = s.assessment_id
			WHERE a.id = $1 AND a.status <> 'published')`, assessmentID, groupID, count)
	if err != nil {
		return err
	}
	if res == 0 {
		return ErrStatus
	}
	if err := recomputeFinished(ctx, c, assessmentID); err != nil {
		return err
	}
	return tx.Commit()
}

// MoveGroup moves a group one place up (-1) or down (+1) in its section,
// past the question or group next to it. Only drafts change. It reports
// whether it moved (not past either end).
func (s *Store) MoveGroup(ctx context.Context, assessmentID, groupID string, step int) (bool, error) {
	tx, c, err := s.begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var sectionID string
	err = c.row(ctx, `
		SELECT g.section_id FROM question_groups g
		JOIN sections s ON s.id = g.section_id JOIN assessments a ON a.id = s.assessment_id
		WHERE g.id = $2 AND a.id = $1 AND a.status = 'draft'`, assessmentID, groupID).Scan(&sectionID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrStatus
	}
	if err != nil {
		return false, err
	}
	// The section's places: questions outside groups and groups share one
	// order.
	type place struct{ table, id string }
	rows, err := c.query(ctx, `
		SELECT 'questions', id, position FROM questions WHERE section_id = $1 AND group_id IS NULL
		UNION ALL
		SELECT 'question_groups', id, position FROM question_groups WHERE section_id = $1
		ORDER BY 3, 2`, sectionID)
	if err != nil {
		return false, err
	}
	var places []place
	at := -1
	for rows.Next() {
		var p place
		var pos int
		if err := rows.Scan(&p.table, &p.id, &pos); err != nil {
			rows.Close()
			return false, err
		}
		if p.table == "question_groups" && p.id == groupID {
			at = len(places)
		}
		places = append(places, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return false, err
	}
	to := at + step
	if at < 0 || to < 0 || to >= len(places) {
		return false, nil
	}
	places[at], places[to] = places[to], places[at]
	for i, p := range places {
		if _, err := c.exec(ctx, `UPDATE `+p.table+` SET position = $2 WHERE id = $1`, p.id, i+1); err != nil {
			return false, err
		}
	}
	return true, tx.Commit()
}
