package web

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/penlumen/penlumen.ams/internal/auth"
	"github.com/penlumen/penlumen.ams/internal/store"
)

// KeepEvidence is how long photos, sound clips and alerts are kept after an exam closes.
const KeepEvidence = 30 * 24 * time.Hour

// maxPhoto is the largest photo accepted (the exam screen sends ~30–80 KB).
const maxPhoto = 400 << 10

// snapshot receives a photo from the exam screen of a monitored exam.
func (s *Server) snapshot(w http.ResponseWriter, r *http.Request, user *auth.User) {
	r.Header.Set("Accept", "application/json")
	at, ok := s.loadAttempt(w, r, user)
	if !ok {
		return
	}
	a, err := s.store.Assessment(r.Context(), at.AssessmentID)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	source, reason := r.URL.Query().Get("source"), r.URL.Query().Get("reason")
	if !a.Settings.Proctoring || (source != "camera" && source != "screen") || !store.SnapshotReasons[reason] {
		s.fail(w, r, http.StatusBadRequest, "Bad photo.")
		return
	}
	img, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxPhoto))
	// JPEG files start FF D8 FF; anything else isn't kept.
	if err != nil || len(img) < 3 || !bytes.HasPrefix(img, []byte{0xFF, 0xD8, 0xFF}) {
		s.fail(w, r, http.StatusBadRequest, "Bad photo.")
		return
	}
	if err := s.store.AddSnapshot(r.Context(), at.ID, source, reason, img); err != nil {
		s.failErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type evidenceItem struct {
	At     time.Time
	Label  string
	Photos []store.Snapshot
	Clips  []store.Recording
}

// near: taken within a few seconds of an alert (sound clips start a little
// before it and are sent once they end).
func near(taken, alert time.Time, after time.Duration) bool {
	d := taken.Sub(alert)
	return d > -10*time.Second && d < after
}

// evidenceData is one student's alerts with the photos and sound clips
// taken with them, for the evidence page and its refresh.
func (s *Server) evidenceData(ctx context.Context, a store.Assessment, at store.Attempt) (map[string]any, error) {
	events, err := s.store.Events(ctx, at.ID)
	if err != nil {
		return nil, err
	}
	snaps, err := s.store.Snapshots(ctx, at.ID)
	if err != nil {
		return nil, err
	}
	clips, err := s.store.Recordings(ctx, at.ID)
	if err != nil {
		return nil, err
	}
	// The start photo first, then each alert with what was taken with it.
	var items []evidenceItem
	used, usedClip := map[int64]bool{}, map[int64]bool{}
	for _, sn := range snaps {
		if sn.Reason == "start" {
			items = append(items, evidenceItem{At: sn.TakenAt, Label: "Start of the exam", Photos: []store.Snapshot{sn}})
			used[sn.ID] = true
		}
	}
	for _, e := range events {
		if e.Kind == "returned" || e.Kind == "monitoring_on" {
			continue
		}
		item := evidenceItem{At: e.At, Label: store.EventKinds[e.Kind]}
		for _, sn := range snaps {
			if !used[sn.ID] && sn.Reason == e.Kind && near(sn.TakenAt, e.At, 15*time.Second) {
				item.Photos = append(item.Photos, sn)
				used[sn.ID] = true
			}
		}
		for _, c := range clips {
			if !usedClip[c.ID] && c.Reason == e.Kind && near(c.TakenAt, e.At, 45*time.Second) {
				item.Clips = append(item.Clips, c)
				usedClip[c.ID] = true
			}
		}
		items = append(items, item)
	}
	for _, sn := range snaps {
		if !used[sn.ID] {
			items = append(items, evidenceItem{At: sn.TakenAt, Label: store.EventKinds[sn.Reason], Photos: []store.Snapshot{sn}})
		}
	}
	for _, c := range clips {
		if !usedClip[c.ID] {
			items = append(items, evidenceItem{At: c.TakenAt, Label: store.EventKinds[c.Reason], Clips: []store.Recording{c}})
		}
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].At.Before(items[j].At) })
	return map[string]any{
		"A": a, "Attempt": at, "Items": items, "Section": "monitor",
		"DeleteOn": a.ClosesAt.Add(KeepEvidence),
		"Writing":  at.Status == "in_progress",
	}, nil
}

// evidenceAttempt loads the assessment and one of its attempts for staff.
func (s *Server) evidenceAttempt(w http.ResponseWriter, r *http.Request, user *auth.User) (store.Assessment, store.Attempt, bool) {
	a, ok := s.loadForStaff(w, r, user)
	if !ok {
		return a, store.Attempt{}, false
	}
	at, err := s.store.Attempt(r.Context(), r.PathValue("attempt"))
	if err != nil || at.AssessmentID != a.ID {
		s.failErr(w, r, store.ErrNotFound)
		return a, at, false
	}
	return a, at, true
}

// evidence shows one student's alerts, photos and sound clips.
func (s *Server) evidence(w http.ResponseWriter, r *http.Request, user *auth.User) {
	a, at, ok := s.evidenceAttempt(w, r, user)
	if !ok {
		return
	}
	data, err := s.evidenceData(r.Context(), a, at)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	data["Notice"] = r.URL.Query().Get("notice")
	s.render(w, r, http.StatusOK, "evidence.html", data)
}

// evidenceLive is the part of the evidence page that refreshes itself, so
// new alerts, photos and clips show as they come in.
func (s *Server) evidenceLive(w http.ResponseWriter, r *http.Request, user *auth.User) {
	a, at, ok := s.evidenceAttempt(w, r, user)
	if !ok {
		return
	}
	data, err := s.evidenceData(r.Context(), a, at)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	s.renderBlock(w, r, http.StatusOK, "evidence.html", "evidence-list", data)
}

// deleteEvidence erases all of one student's photos, sound clips and
// alerts, once they've finished.
func (s *Server) deleteEvidence(w http.ResponseWriter, r *http.Request, user *auth.User) {
	a, at, ok := s.evidenceAttempt(w, r, user)
	if !ok {
		return
	}
	here := "/monitor/" + a.ID + "/students/" + at.ID
	if at.Status == "in_progress" {
		back(w, r, here, "They're still writing. Delete it once they've finished.")
		return
	}
	if _, err := s.store.DeleteEvidence(r.Context(), at.ID); err != nil {
		s.failErr(w, r, err)
		return
	}
	slog.Info("evidence deleted", "attempt", at.ID, "by", user.Sub)
	back(w, r, here, "Deleted their photos, sound recordings and alerts.")
}

// evidenceKinds maps the URL's kind to its table.
var evidenceKinds = map[string]string{"photo": "snapshots", "recording": "recordings"}

// evidenceOwned finds the attempt and assessment of a photo or clip, for
// staff of the assessment's branch.
func (s *Server) evidenceOwned(w http.ResponseWriter, r *http.Request, user *auth.User, table, rawID string) (int64, store.Assessment, store.Attempt, bool) {
	id, err := strconv.ParseInt(rawID, 10, 64)
	if err != nil || table == "" {
		http.NotFound(w, r)
		return 0, store.Assessment{}, store.Attempt{}, false
	}
	attemptID, err := s.store.EvidenceOwner(r.Context(), table, id)
	if err != nil {
		s.failErr(w, r, err)
		return 0, store.Assessment{}, store.Attempt{}, false
	}
	at, err := s.store.Attempt(r.Context(), attemptID)
	if err != nil {
		s.failErr(w, r, err)
		return 0, store.Assessment{}, at, false
	}
	a, err := s.store.Assessment(r.Context(), at.AssessmentID)
	if err != nil || a.SchoolUUID != user.SchoolUUID || !contains(user.BranchUUIDs, a.BranchUUID) {
		s.failErr(w, r, store.ErrNotFound)
		return 0, a, at, false
	}
	return id, a, at, true
}

// deleteEvidenceItem erases one photo or sound clip.
func (s *Server) deleteEvidenceItem(w http.ResponseWriter, r *http.Request, user *auth.User) {
	table := evidenceKinds[r.PathValue("kind")]
	id, a, at, ok := s.evidenceOwned(w, r, user, table, r.PathValue("item"))
	if !ok {
		return
	}
	if err := s.store.DeleteEvidenceItem(r.Context(), table, id); err != nil {
		s.failErr(w, r, err)
		return
	}
	slog.Info("evidence item deleted", "kind", r.PathValue("kind"), "id", id, "by", user.Sub)
	noun := "Photo"
	if table == "recordings" {
		noun = "Recording"
	}
	back(w, r, "/monitor/"+a.ID+"/students/"+at.ID, noun+" deleted.")
}

// recordingAudio plays one sound clip to staff of the assessment's branch.
func (s *Server) recordingAudio(w http.ResponseWriter, r *http.Request, user *auth.User) {
	id, _, _, ok := s.evidenceOwned(w, r, user, "recordings", r.PathValue("id"))
	if !ok {
		return
	}
	audio, mime, _, err := s.store.RecordingAudio(r.Context(), id)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	w.Header().Set("Content-Type", mime)
	w.Header().Set("Cache-Control", "private, max-age=3600")
	// ServeContent answers range requests, so the player can seek.
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(audio))
}

// maxRecording is the largest sound clip accepted (~25 s of speech is
// ~100 KB).
const maxRecording = 1 << 20

// audioType is a clip's type, if its first bytes are a WebM, Ogg or MP4
// file (what browsers record).
func audioType(b []byte) string {
	switch {
	case bytes.HasPrefix(b, []byte{0x1A, 0x45, 0xDF, 0xA3}):
		return "audio/webm"
	case bytes.HasPrefix(b, []byte("OggS")):
		return "audio/ogg"
	case len(b) > 8 && string(b[4:8]) == "ftyp":
		return "audio/mp4"
	}
	return ""
}

// recording receives a sound clip from the exam screen, recorded when
// talking or noise was heard.
func (s *Server) recording(w http.ResponseWriter, r *http.Request, user *auth.User) {
	r.Header.Set("Accept", "application/json")
	at, ok := s.loadAttempt(w, r, user)
	if !ok {
		return
	}
	a, err := s.store.Assessment(r.Context(), at.AssessmentID)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	reason := r.URL.Query().Get("reason")
	if !a.Settings.Proctoring || reason != "noise" {
		s.fail(w, r, http.StatusBadRequest, "Bad recording.")
		return
	}
	audio, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRecording))
	mime := audioType(audio)
	if err != nil || mime == "" {
		s.fail(w, r, http.StatusBadRequest, "Bad recording.")
		return
	}
	if err := s.store.AddRecording(r.Context(), at.ID, reason, mime, audio); err != nil {
		s.failErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// snapshotImage serves one photo to staff of the assessment's branch.
func (s *Server) snapshotImage(w http.ResponseWriter, r *http.Request, user *auth.User) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	img, attemptID, err := s.store.SnapshotImage(r.Context(), id)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	at, err := s.store.Attempt(r.Context(), attemptID)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	a, err := s.store.Assessment(r.Context(), at.AssessmentID)
	if err != nil || a.SchoolUUID != user.SchoolUUID || !contains(user.BranchUUIDs, a.BranchUUID) {
		s.failErr(w, r, store.ErrNotFound)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	w.Write(img)
}

// StartCleanup deletes photos, sound clips and alerts of exams that closed more than
// KeepEvidence ago, now and then every hour, until ctx ends.
func (s *Server) StartCleanup(ctx context.Context) {
	clean := func() {
		snaps, events, err := s.store.Purge(ctx, s.now().Add(-KeepEvidence))
		if err != nil {
			slog.Error("deleting old monitoring photos", "error", err)
			return
		}
		if snaps+events > 0 {
			slog.Info("deleted old monitoring photos and alerts", "photos", snaps, "alerts", events)
		}
	}
	go func() {
		clean()
		tick := time.NewTicker(time.Hour)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				clean()
			}
		}
	}()
}
