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

	"github.com/penlumen/penlumen.aes/internal/auth"
	"github.com/penlumen/penlumen.aes/internal/store"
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
	// Camera and Screen are the video clips of the alert, in order (the
	// seconds before it, then after); Clips are sound-only ones.
	Camera, Screen, Clips []store.Recording
}

// add puts a clip in the right list.
func (it *evidenceItem) add(c store.Recording) {
	switch c.Source {
	case "camera":
		it.Camera = append(it.Camera, c)
	case "screen":
		it.Screen = append(it.Screen, c)
	default:
		it.Clips = append(it.Clips, c)
	}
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
		// Clips arrive once recorded: up to a minute or two after the alert
		// when the page was in the background.
		for _, c := range clips {
			if !usedClip[c.ID] && c.Reason == e.Kind && near(c.TakenAt, e.At, 150*time.Second) {
				item.add(c)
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
			item := evidenceItem{At: c.TakenAt, Label: store.EventKinds[c.Reason]}
			item.add(c)
			items = append(items, item)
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
	back(w, r, here, "Deleted their clips, photos and alerts.")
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
		noun = "Clip"
	}
	back(w, r, "/monitor/"+a.ID+"/students/"+at.ID, noun+" deleted.")
}

// recordingMedia plays one clip to staff of the assessment's branch.
func (s *Server) recordingMedia(w http.ResponseWriter, r *http.Request, user *auth.User) {
	id, _, _, ok := s.evidenceOwned(w, r, user, "recordings", r.PathValue("id"))
	if !ok {
		return
	}
	media, mime, _, err := s.store.RecordingMedia(r.Context(), id)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	w.Header().Set("Content-Type", mime)
	w.Header().Set("Cache-Control", "private, max-age=3600")
	// ServeContent answers range requests, so the player can seek.
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(media))
}

// maxRecording is the largest clip accepted. A clip is ~10–25 s (~1–2 MB);
// in a background tab the browser may let one run on for a minute.
const maxRecording = 8 << 20

// mediaType is a clip's type, if its first bytes are a WebM, Ogg or MP4
// file (what browsers record): video for camera and screen clips.
func mediaType(b []byte, video bool) string {
	kind := "audio/"
	if video {
		kind = "video/"
	}
	switch {
	case bytes.HasPrefix(b, []byte{0x1A, 0x45, 0xDF, 0xA3}):
		return kind + "webm"
	case bytes.HasPrefix(b, []byte("OggS")) && !video:
		return kind + "ogg"
	case len(b) > 8 && string(b[4:8]) == "ftyp":
		return kind + "mp4"
	}
	return ""
}

// recording receives a clip from the exam screen, recorded around an
// alert: the camera (with its sound) or the screen. (Exam pages from before
// video send sound alone, without a source.)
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
	source, reason := r.URL.Query().Get("source"), r.URL.Query().Get("reason")
	if source == "" {
		source = "sound"
	}
	if !a.Settings.Proctoring || !store.ClipSources[source] || reason == "start" || !store.SnapshotReasons[reason] {
		s.fail(w, r, http.StatusBadRequest, "Bad recording.")
		return
	}
	media, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRecording))
	mime := mediaType(media, source != "sound")
	if err != nil || mime == "" {
		s.fail(w, r, http.StatusBadRequest, "Bad recording.")
		return
	}
	if err := s.store.AddRecording(r.Context(), at.ID, source, reason, mime, media); err != nil {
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
