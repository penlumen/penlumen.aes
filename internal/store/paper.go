package store

import (
	"context"
	"time"
)

// Written (paper) assessments: students sit them on paper in class. A
// teacher records each student's score and uploads the marked script; the
// score is kept as a submitted attempt, so submissions, reports and sending
// to report cards work as for CBT.

// MaxScriptPage is the biggest script page (a photo or PDF) kept, in bytes.
const MaxScriptPage = 10 << 20

// Written is true for an assessment sat on paper.
func (a Assessment) Written() bool { return a.Settings.Format == FormatWritten }

const (
	FormatCBT     = "cbt"
	FormatWritten = "written"
)

// SavePaperScore records a student's score on a written assessment (marks
// out of the paper's total), creating their attempt if they have none.
func (s *Store) SavePaperScore(ctx context.Context, a Attempt, score *float64) (Attempt, error) {
	at, err := s.StartAttempt(ctx, Attempt{
		AssessmentID: a.AssessmentID, StudentUUID: a.StudentUUID, StudentName: a.StudentName,
		RegNumber: a.RegNumber, ClassUUID: a.ClassUUID, Deadline: time.Now(),
	})
	if err != nil {
		return at, err
	}
	if score != nil {
		if _, err := s.c().exec(ctx, `
			UPDATE attempts SET score = $2, status = 'submitted',
				submitted_at = coalesce(submitted_at, now())
			WHERE id = $1`, at.ID, *score); err != nil {
			return at, err
		}
	} else if _, err := s.c().exec(ctx, `
		UPDATE attempts SET status = 'submitted', submitted_at = coalesce(submitted_at, now())
		WHERE id = $1`, at.ID); err != nil {
		return at, err
	}
	return s.Attempt(ctx, at.ID)
}

// AddScriptPage keeps a page of a student's marked script.
func (s *Store) AddScriptPage(ctx context.Context, assessmentID, attemptID, by, contentType string, data []byte) (string, error) {
	id := newID()
	_, err := s.c().exec(ctx, `
		INSERT INTO images (id, assessment_id, attempt_id, uploaded_by, content_type, data)
		VALUES ($1, $2, $3, $4, $5, $6)`, id, assessmentID, attemptID, by, contentType, data)
	return id, err
}

// ScriptPages lists an assessment's script pages (without their bytes), by
// attempt, in the order they were uploaded.
func (s *Store) ScriptPages(ctx context.Context, assessmentID string) (map[string][]Image, error) {
	rows, err := s.c().query(ctx, `
		SELECT id, assessment_id, CAST(attempt_id AS TEXT), content_type FROM images
		WHERE assessment_id = $1 AND attempt_id IS NOT NULL
		ORDER BY created_at, id`, assessmentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]Image{}
	for rows.Next() {
		var im Image
		if err := rows.Scan(&im.ID, &im.AssessmentID, &im.AttemptID, &im.ContentType); err != nil {
			return nil, err
		}
		out[im.AttemptID] = append(out[im.AttemptID], im)
	}
	return out, rows.Err()
}

// DeleteScriptPage removes one page of a script.
func (s *Store) DeleteScriptPage(ctx context.Context, assessmentID, imageID string) error {
	n, err := s.c().exec(ctx, `DELETE FROM images
		WHERE id = $1 AND assessment_id = $2 AND attempt_id IS NOT NULL`, imageID, assessmentID)
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}
