package store

import (
	"context"
	"errors"
	"time"

	"database/sql"
)

// Events the exam screen reports, and what the invigilator sees. Anything
// else is refused.
var EventKinds = map[string]string{
	"left_page":     "Left the exam page",
	"returned":      "Came back to the exam page",
	"noise":         "Talking or noise",
	"camera_off":    "Camera turned off",
	"mic_off":       "Microphone turned off",
	"screen_off":    "Screen sharing stopped",
	"monitoring_on": "Camera, microphone and screen on",
}

// SnapshotReasons are why a photo may be taken.
var SnapshotReasons = map[string]bool{
	"start": true, "left_page": true, "noise": true,
	"camera_off": true, "mic_off": true, "screen_off": true,
}

type Snapshot struct {
	ID      int64
	Source  string // camera or screen
	Reason  string
	TakenAt time.Time
}

// AddSnapshot keeps a photo for an attempt still being written.
func (s *Store) AddSnapshot(ctx context.Context, attemptID, source, reason string, image []byte) error {
	n, err := s.c().exec(ctx, `
		INSERT INTO snapshots (attempt_id, source, reason, image)
		SELECT id, $2, $3, $4 FROM attempts
		WHERE id = $1 AND status = 'in_progress'
		  AND deadline >= $5`,
		attemptID, source, reason, image, time.Now().Add(-Grace))
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrClosed
	}
	return nil
}

// Snapshots lists an attempt's photos, oldest first (without the images).
func (s *Store) Snapshots(ctx context.Context, attemptID string) ([]Snapshot, error) {
	rows, err := s.c().query(ctx, `SELECT id, source, reason, taken_at FROM snapshots
		WHERE attempt_id = $1 ORDER BY taken_at, id`, attemptID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Snapshot
	for rows.Next() {
		var sn Snapshot
		if err := rows.Scan(&sn.ID, &sn.Source, &sn.Reason, &sn.TakenAt); err != nil {
			return nil, err
		}
		out = append(out, sn)
	}
	return out, rows.Err()
}

// SnapshotImage is one photo and the attempt it belongs to.
func (s *Store) SnapshotImage(ctx context.Context, id int64) ([]byte, string, error) {
	var img []byte
	var attemptID string
	err := s.c().row(ctx, `SELECT image, attempt_id FROM snapshots WHERE id = $1`, id).Scan(&img, &attemptID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", ErrNotFound
	}
	return img, attemptID, err
}

// HasEvent reports whether an attempt has had an event of this kind.
func (s *Store) HasEvent(ctx context.Context, attemptID, kind string) (bool, error) {
	var ok bool
	err := s.c().row(ctx, `SELECT EXISTS (SELECT 1 FROM monitoring
		WHERE attempt_id = $1 AND kind = $2)`, attemptID, kind).Scan(&ok)
	return ok, err
}

type Event struct {
	Kind string
	At   time.Time
}

// Events lists what the exam screen reported for an attempt, oldest first.
func (s *Store) Events(ctx context.Context, attemptID string) ([]Event, error) {
	rows, err := s.c().query(ctx, `SELECT kind, at FROM monitoring
		WHERE attempt_id = $1 ORDER BY at, id`, attemptID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		if err := rows.Scan(&e.Kind, &e.At); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// Purge deletes photos, sound clips and alerts of assessments that closed before
// `before`, keeping attempts, answers and marks. It returns how many photos
// and clips, and how many alerts went.
func (s *Store) Purge(ctx context.Context, before time.Time) (int64, int64, error) {
	old := `attempt_id IN (SELECT t.id FROM attempts t JOIN assessments a ON a.id = t.assessment_id
	                        WHERE a.closes_at < $1)`
	snaps, err := s.c().exec(ctx, `DELETE FROM snapshots WHERE `+old, before)
	if err != nil {
		return 0, 0, err
	}
	clips, err := s.c().exec(ctx, `DELETE FROM recordings WHERE `+old, before)
	if err != nil {
		return 0, 0, err
	}
	events, err := s.c().exec(ctx, `DELETE FROM monitoring WHERE `+old, before)
	if err != nil {
		return 0, 0, err
	}
	return snaps + clips, events, nil
}

// ---------- Clips ----------

// MaxClips is the most clips kept for one attempt, so a broken or tampered
// exam page can't fill the disk.
const MaxClips = 300

// ClipSources are what a clip shows: the camera (with its sound), the
// screen, or sound alone (clips from before video).
var ClipSources = map[string]bool{"camera": true, "screen": true, "sound": true}

type Recording struct {
	ID      int64
	Source  string // camera, screen or sound
	Reason  string
	Mime    string
	TakenAt time.Time
}

// Video: a camera or screen clip, not sound alone.
func (r Recording) Video() bool { return r.Source != "sound" }

// AddRecording keeps a clip for an attempt still being written.
func (s *Store) AddRecording(ctx context.Context, attemptID, source, reason, mime string, media []byte) error {
	n, err := s.c().exec(ctx, `
		INSERT INTO recordings (attempt_id, source, reason, mime, media)
		SELECT id, $2, $3, $4, $5 FROM attempts
		WHERE id = $1 AND status = 'in_progress'
		  AND deadline >= $6
		  AND (SELECT count(*) FROM recordings WHERE attempt_id = $1) < $7`,
		attemptID, source, reason, mime, media, time.Now().Add(-Grace), MaxClips)
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrClosed
	}
	return nil
}

// Recordings lists an attempt's clips, oldest first (without the media).
func (s *Store) Recordings(ctx context.Context, attemptID string) ([]Recording, error) {
	rows, err := s.c().query(ctx, `SELECT id, source, reason, mime, taken_at FROM recordings
		WHERE attempt_id = $1 ORDER BY taken_at, id`, attemptID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Recording
	for rows.Next() {
		var rc Recording
		if err := rows.Scan(&rc.ID, &rc.Source, &rc.Reason, &rc.Mime, &rc.TakenAt); err != nil {
			return nil, err
		}
		out = append(out, rc)
	}
	return out, rows.Err()
}

// RecordingMedia is one clip, its type and the attempt it belongs to.
func (s *Store) RecordingMedia(ctx context.Context, id int64) (media []byte, mime, attemptID string, err error) {
	err = s.c().row(ctx, `SELECT media, mime, attempt_id FROM recordings WHERE id = $1`, id).Scan(&media, &mime, &attemptID)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return
}

// EvidenceOwner is the attempt a photo ("snapshots") or clip
// ("recordings") belongs to.
func (s *Store) EvidenceOwner(ctx context.Context, table string, id int64) (string, error) {
	if table != "snapshots" && table != "recordings" {
		return "", ErrNotFound
	}
	var attemptID string
	err := s.c().row(ctx, `SELECT attempt_id FROM `+table+` WHERE id = $1`, id).Scan(&attemptID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return attemptID, err
}

// DeleteEvidenceItem erases one photo ("snapshots") or clip ("recordings").
func (s *Store) DeleteEvidenceItem(ctx context.Context, table string, id int64) error {
	if table != "snapshots" && table != "recordings" {
		return ErrNotFound
	}
	_, err := s.c().exec(ctx, `DELETE FROM `+table+` WHERE id = $1`, id)
	return err
}

// DeleteEvidence erases the photos, sound clips and alerts of finished
// attempts (a student still writing keeps theirs, as the monitor needs
// them). It returns how many attempts had any.
func (s *Store) DeleteEvidence(ctx context.Context, attemptIDs ...string) (int, error) {
	if len(attemptIDs) == 0 {
		return 0, nil
	}
	tx, c, err := s.begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	cleared := 0
	for _, id := range attemptIDs {
		var any int64
		for _, table := range []string{"snapshots", "recordings", "monitoring"} {
			n, err := c.exec(ctx, `DELETE FROM `+table+` WHERE attempt_id = $1
				AND attempt_id IN (SELECT id FROM attempts WHERE status <> 'in_progress')`, id)
			if err != nil {
				return 0, err
			}
			any += n
		}
		if any > 0 {
			cleared++
		}
	}
	return cleared, tx.Commit()
}

// SentAttempts are an assessment's finished attempts of these students.
func (s *Store) SentAttempts(ctx context.Context, assessmentID string, studentUUIDs []string) ([]string, error) {
	want := map[string]bool{}
	for _, u := range studentUUIDs {
		want[u] = true
	}
	rows, err := s.c().query(ctx, `SELECT id, student_uuid FROM attempts
		WHERE assessment_id = $1 AND status <> 'in_progress'`, assessmentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id, student string
		if err := rows.Scan(&id, &student); err != nil {
			return nil, err
		}
		if want[student] {
			out = append(out, id)
		}
	}
	return out, rows.Err()
}
