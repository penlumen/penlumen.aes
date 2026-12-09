package web

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/penlumen/penlumen.aes/internal/auth"
	"github.com/penlumen/penlumen.aes/internal/marking"
	"github.com/penlumen/penlumen.aes/internal/sms"
	"github.com/penlumen/penlumen.aes/internal/store"
)

type resultRow struct {
	store.Attempt
	Report  float64
	Outcome *sms.ScoreOutcome
}

// resultRows finishes timed-out attempts, then lists everyone with their
// score on the report and what Penlumen School said last time.
func (s *Server) resultRows(ctx context.Context, a store.Assessment) ([]resultRow, sms.ScoresResult, error) {
	var report sms.ScoresResult
	if err := s.finishExpired(ctx, a); err != nil {
		return nil, report, err
	}
	attempts, err := s.store.Attempts(ctx, a.ID)
	if err != nil {
		return nil, report, err
	}
	if len(a.PublishReport) > 0 {
		_ = json.Unmarshal(a.PublishReport, &report)
	}
	outcomes := map[string]*sms.ScoreOutcome{}
	for i := range report.Results {
		outcomes[report.Results[i].StudentUUID] = &report.Results[i]
	}
	rows := make([]resultRow, len(attempts))
	for i, at := range attempts {
		rows[i] = resultRow{Attempt: at, Outcome: outcomes[at.StudentUUID]}
		if at.Score != nil {
			rows[i].Report = marking.ToReport(*at.Score, a.TotalMarks, a.ReportMarks)
		}
	}
	return rows, report, nil
}

func (s *Server) submissions(w http.ResponseWriter, r *http.Request, user *auth.User) {
	a, ok := s.loadForStaff(w, r, user)
	if !ok {
		return
	}
	rows, report, err := s.resultRows(r.Context(), a)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	unmarked, err := s.store.Unmarked(r.Context(), a.ID)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	writing := 0
	for _, row := range rows {
		if row.Status == "in_progress" {
			writing++
		}
	}
	window := a.Window(s.now())
	finished := len(rows) - writing
	s.render(w, r, http.StatusOK, "submissions.html", map[string]any{
		"A":         a,
		"Window":    window,
		"Rows":      rows,
		"Writing":   writing,
		"Finished":  finished,
		"Unmarked":  unmarked,
		"Report":    report,
		"Connected": s.school != nil,
		"CanPublish": s.school != nil && (window == "closed" || window == "published") && writing == 0 &&
			unmarked == 0 && finished > 0,
		"Notice": r.URL.Query().Get("notice"),
	})
}

// finishExpired marks attempts whose time ran out without a submit.
func (s *Server) finishExpired(ctx context.Context, a store.Assessment) error {
	attempts, err := s.store.Attempts(ctx, a.ID)
	if err != nil {
		return err
	}
	now := s.now()
	for _, at := range attempts {
		if at.Status == "in_progress" && !at.Open(now) {
			if err := s.finishAttempt(ctx, at, "expired"); err != nil {
				return err
			}
		}
	}
	return nil
}

// finishAttempt marks the objective answers and closes the attempt; theory
// answers wait for a teacher.
func (s *Server) finishAttempt(ctx context.Context, at store.Attempt, status string) error {
	questions, err := s.store.Questions(ctx, at.AssessmentID)
	if err != nil {
		return err
	}
	responses, err := s.store.Responses(ctx, at.ID)
	if err != nil {
		return err
	}
	mq := make([]marking.Question, len(questions))
	for i, q := range questions {
		mq[i] = marking.Question{ID: q.ID, Marks: q.Marks, Answer: q.Answer}
	}
	answers := map[string]*int{}
	for id, resp := range responses {
		answers[id] = resp.Answer
	}
	return s.store.FinishAttempt(ctx, at.ID, status, marking.Objective(mq, answers).PerQuestion)
}

func (s *Server) publish(w http.ResponseWriter, r *http.Request, user *auth.User) {
	a, ok := s.loadForStaff(w, r, user)
	if !ok {
		return
	}
	here := "/assessments/" + a.ID + "/submissions"
	if s.school == nil {
		back(w, r, here, "Report cards are in Penlumen School, which isn't connected. Export the scores as CSV instead.")
		return
	}
	if window := a.Window(s.now()); window != "closed" && window != "published" {
		back(w, r, here, "End the exam before sending scores.")
		return
	}
	rows, _, err := s.resultRows(r.Context(), a)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	if n, err := s.store.Unmarked(r.Context(), a.ID); err != nil || n > 0 {
		back(w, r, here, fmt.Sprintf("%d written %s still to mark.", n, plural(n, "answer is", "answers are")))
		return
	}
	// Replace the report's score with this test's (the default), or add it
	// to what the report has.
	mode := "replace"
	if r.PostFormValue("mode") == "append" {
		mode = "append"
	}
	parts := scoreParts(a)
	if a.IsBoth() {
		// Split each score in the ratio of the branch's CA and exam limits.
		school, err := s.dir.School(r.Context())
		if err != nil {
			s.failErr(w, r, err)
			return
		}
		var ca, exam float64
		for _, b := range school.Branches {
			if b.UUID == a.BranchUUID {
				ca, exam = b.AssessmentMax, b.ExaminationMax
			}
		}
		if ca+exam <= 0 {
			back(w, r, here, "The branch's CA and exam limits aren't set in Penlumen School.")
			return
		}
		parts[0].share, parts[1].share = ca/(ca+exam), exam/(ca+exam)
	}
	var results []sms.ScoresResult
	for _, part := range parts {
		batch := sms.Scores{
			SourceID:     part.source,
			Title:        a.Title,
			Subject:      a.Subject,
			SubjectUUID:  a.SubjectUUID,
			Component:    part.component,
			CalendarUUID: a.CalendarUUID,
			Mode:         mode,
		}
		for _, row := range rows {
			if row.Score != nil {
				batch.Scores = append(batch.Scores, sms.StudentMark{StudentUUID: row.StudentUUID, Score: marking.Round2(row.Report * part.share)})
			}
		}
		if len(batch.Scores) == 0 {
			back(w, r, here, "Nobody has sat it yet.")
			return
		}
		result, err := s.school.RecordScores(r.Context(), batch)
		if err != nil {
			s.failErr(w, r, err)
			return
		}
		results = append(results, result)
	}
	result := mergeResults(results)
	if err := s.store.MarkPublished(r.Context(), a.ID, result); err != nil {
		s.failErr(w, r, err)
		return
	}
	// Scores on their reports: the monitoring photos, sound clips and alerts
	// of those students aren't needed any more.
	var sent []string
	for _, o := range result.Results {
		if o.Status == "saved" {
			sent = append(sent, o.StudentUUID)
		}
	}
	attempts, err := s.store.SentAttempts(r.Context(), a.ID, sent)
	if err == nil {
		var cleared int
		if cleared, err = s.store.DeleteEvidence(r.Context(), attempts...); err == nil && cleared > 0 {
			slog.Info("evidence deleted after sending scores", "assessment", a.ID, "students", cleared)
		}
	}
	if err != nil {
		slog.Error("deleting evidence after sending scores", "assessment", a.ID, "error", err)
	}
	http.Redirect(w, r, here, http.StatusSeeOther)
}

func (s *Server) exportSubmissions(w http.ResponseWriter, r *http.Request, user *auth.User) {
	a, ok := s.loadForStaff(w, r, user)
	if !ok {
		return
	}
	rows, _, err := s.resultRows(r.Context(), a)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	sendCSV(w, slug(a.Subject+" "+a.Title)+"-submissions.csv")
	cw := csv.NewWriter(w)
	cw.Write([]string{"student", "reg_number", "status", "score", "out_of", "report_score", "report_out_of", "penlumen_school"})
	f := func(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }
	for _, row := range rows {
		score, report := "", ""
		if row.Score != nil {
			score, report = f(*row.Score), f(row.Report)
		}
		sent := "not sent"
		if row.Outcome != nil {
			sent = row.Outcome.Status
			if row.Outcome.Message != "" {
				sent += ": " + row.Outcome.Message
			}
		}
		cw.Write([]string{row.StudentName, row.RegNumber, statusName(row.Status), score, f(a.TotalMarks), report, f(a.ReportMarks), sent})
	}
	cw.Flush()
	if err := cw.Error(); err != nil {
		slog.Error("export submissions", "error", err)
	}
}

func statusName(status string) string {
	switch status {
	case "in_progress":
		return "writing"
	case "expired":
		return "time ran out"
	}
	return "submitted"
}

// changeAttempt resets or deletes one student's attempt, whatever its state.
// If their score was already sent, it's taken off their report card first;
// if Penlumen School can't be reached, nothing changes.
func (s *Server) changeAttempt(w http.ResponseWriter, r *http.Request, user *auth.User) {
	a, ok := s.loadForStaff(w, r, user)
	if !ok {
		return
	}
	here := "/assessments/" + a.ID + "/submissions"
	at, err := s.store.Attempt(r.Context(), r.PathValue("attempt"))
	if err != nil || at.AssessmentID != a.ID {
		s.failErr(w, r, store.ErrNotFound)
		return
	}
	action := r.PathValue("action")
	if action != "reopen" && action != "delete" {
		s.fail(w, r, http.StatusNotFound, "Unknown action.")
		return
	}
	minutes, _ := strconv.Atoi(r.PostFormValue("minutes"))
	switch {
	case action == "reopen" && at.Status == "in_progress":
		back(w, r, here, at.StudentName+" is still writing. Give them more time from Monitoring instead.")
		return
	case action == "reopen" && (minutes < 1 || minutes > 240):
		back(w, r, here, "Choose from 1 to 240 minutes.")
		return
	case action == "delete" && r.PostFormValue("confirm") != "on":
		back(w, r, here, "Tick the box to confirm, then try again.")
		return
	}
	if a.PublishedAt != nil && s.school != nil {
		for _, part := range scoreParts(a) {
			if err := s.school.WithdrawStudentScore(r.Context(), part.source, at.StudentUUID); err != nil {
				s.failErr(w, r, err)
				return
			}
		}
	}
	var notice string
	if action == "reopen" {
		// Their answers stay; they carry on, even if the exam has ended.
		deadline := s.now().Add(time.Duration(minutes) * time.Minute)
		if err := s.store.ReopenAttempt(r.Context(), at.ID, deadline); err != nil {
			s.failErr(w, r, err)
			return
		}
		notice = fmt.Sprintf("Reopened %s's exam: they can carry on with their answers for %d %s from now.", at.StudentName, minutes, plural(minutes, "minute", "minutes"))
	} else {
		if err := s.store.DeleteAttempt(r.Context(), at.ID); err != nil {
			s.failErr(w, r, err)
			return
		}
		notice = fmt.Sprintf("Deleted %s's exam.", at.StudentName)
		if a.Window(s.now()) == "open" {
			notice += " They can start again while it's open."
		}
	}
	if a.PublishedAt != nil && s.school != nil {
		notice += " Their score was taken off their report card; send scores again once they're done."
	}
	slog.Info("attempt "+action, "assessment", a.ID, "attempt", at.ID, "student", at.StudentUUID, "by", user.Sub)
	back(w, r, here, notice)
}

// scorePart is one report column an assessment's scores go to.
type scorePart struct {
	source    string  // its source_id in Penlumen School
	component string  // assessment or examination
	share     float64 // of the report score
}

// scoreParts: one column, or for a CA + Examination assessment both (each
// with its own source_id, so each can be sent again or withdrawn).
func scoreParts(a store.Assessment) []scorePart {
	if a.IsBoth() {
		return []scorePart{
			{source: "ams:" + a.ID + ":ca", component: "assessment"},
			{source: "ams:" + a.ID + ":exam", component: "examination"},
		}
	}
	return []scorePart{{source: "ams:" + a.ID, component: a.CountsTowards, share: 1}}
}

// mergeResults combines what Penlumen School said for each column into one
// line per student: saved only if every column was.
func mergeResults(results []sms.ScoresResult) sms.ScoresResult {
	if len(results) == 1 {
		return results[0]
	}
	var out sms.ScoresResult
	byStudent := map[string]int{}
	for _, res := range results {
		for _, o := range res.Results {
			i, ok := byStudent[o.StudentUUID]
			if !ok {
				byStudent[o.StudentUUID] = len(out.Results)
				out.Results = append(out.Results, o)
				continue
			}
			m := &out.Results[i]
			if o.Assessment != nil {
				m.Assessment = o.Assessment
			}
			if o.Examination != nil {
				m.Examination = o.Examination
			}
			if o.Status != "saved" {
				if m.Status == "saved" {
					m.Status, m.Message = o.Status, o.Message
				} else if o.Message != "" && o.Message != m.Message {
					m.Message += "; " + o.Message
				}
			}
		}
	}
	for _, o := range out.Results {
		if o.Status == "saved" {
			out.Saved++
		} else {
			out.Skipped++
		}
	}
	return out
}
