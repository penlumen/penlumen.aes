package web

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"

	"github.com/penlumen/penlumen.aes/internal/auth"
	"github.com/penlumen/penlumen.aes/internal/marking"
	"github.com/penlumen/penlumen.aes/internal/sms"
	"github.com/penlumen/penlumen.aes/internal/store"
)

// Written (paper) assessments: the teacher picks a student, uploads their
// marked script (photos or a PDF) and types the score.

// scriptTypes are the script pages kept, by what their bytes say they are.
var scriptTypes = map[string]bool{
	"image/png": true, "image/jpeg": true, "image/gif": true, "image/webp": true,
	"application/pdf": true,
}

const maxScriptPages = 20

type paperRow struct {
	Student sms.Student
	Attempt *store.Attempt
	Pages   []store.Image
}

type paperForm struct {
	Student, Score string
	Errors         map[string]string
}

func (s *Server) loadPaper(w http.ResponseWriter, r *http.Request, user *auth.User) (store.Assessment, bool) {
	a, ok := s.loadForStaff(w, r, user)
	if !ok {
		return a, false
	}
	if !a.Written() {
		http.Redirect(w, r, "/assessments/"+a.ID, http.StatusFound)
		return a, false
	}
	return a, true
}

// paperRows lists the class's students with their score and script pages,
// plus anyone scored who has since left the class.
func (s *Server) paperRows(r *http.Request, a store.Assessment) ([]paperRow, error) {
	students, err := s.dir.Students(r.Context(), a.ClassUUID)
	if err != nil {
		return nil, err
	}
	attempts, err := s.store.Attempts(r.Context(), a.ID)
	if err != nil {
		return nil, err
	}
	pages, err := s.store.ScriptPages(r.Context(), a.ID)
	if err != nil {
		return nil, err
	}
	byStudent := map[string]store.Attempt{}
	for _, at := range attempts {
		byStudent[at.StudentUUID] = at
	}
	var rows []paperRow
	seen := map[string]bool{}
	for _, st := range students {
		if st.Status != "" && st.Status != "active" {
			continue
		}
		row := paperRow{Student: st}
		if at, ok := byStudent[st.UUID]; ok {
			row.Attempt = &at
			row.Pages = pages[at.ID]
		}
		rows = append(rows, row)
		seen[st.UUID] = true
	}
	for _, at := range attempts {
		if !seen[at.StudentUUID] {
			at := at
			rows = append(rows, paperRow{
				Student: sms.Student{UUID: at.StudentUUID, Name: at.StudentName, RegNumber: at.RegNumber},
				Attempt: &at, Pages: pages[at.ID],
			})
		}
	}
	return rows, nil
}

func (s *Server) paperPage(w http.ResponseWriter, r *http.Request, user *auth.User) {
	a, ok := s.loadPaper(w, r, user)
	if !ok {
		return
	}
	s.renderPaper(w, r, http.StatusOK, a, paperForm{Student: r.URL.Query().Get("student")})
}

func (s *Server) renderPaper(w http.ResponseWriter, r *http.Request, status int, a store.Assessment, f paperForm) {
	rows, err := s.paperRows(r, a)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	scored := 0
	for _, row := range rows {
		if row.Attempt != nil && row.Attempt.Score != nil {
			scored++
		}
	}
	// Next up: the first student still without a score.
	if f.Student == "" {
		for _, row := range rows {
			if row.Attempt == nil || row.Attempt.Score == nil {
				f.Student = row.Student.UUID
				break
			}
		}
	}
	if f.Errors == nil {
		f.Errors = map[string]string{}
	}
	names := s.classNames(r.Context())
	s.render(w, r, status, "paper.html", map[string]any{
		"A": a, "Rows": rows, "F": f, "Scored": scored, "Class": className(a.ClassUUID, names),
		"MaxPages": maxScriptPages, "Notice": r.URL.Query().Get("notice"),
	})
}

func (s *Server) savePaper(w http.ResponseWriter, r *http.Request, user *auth.User) {
	a, ok := s.loadPaper(w, r, user)
	if !ok {
		return
	}
	here := "/assessments/" + a.ID + "/paper"
	r.Body = http.MaxBytesReader(w, r.Body, maxScriptPages*store.MaxScriptPage+1<<20)
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		s.renderPaper(w, r, http.StatusRequestEntityTooLarge, a, paperForm{Errors: map[string]string{
			"script": fmt.Sprintf("That's too much to upload at once: up to %d pages of 10 MB each.", maxScriptPages)}})
		return
	}
	f := paperForm{Student: r.FormValue("student"), Score: strings.TrimSpace(r.FormValue("score")), Errors: map[string]string{}}

	rows, err := s.paperRows(r, a)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	var row *paperRow
	for i := range rows {
		if rows[i].Student.UUID == f.Student {
			row = &rows[i]
		}
	}
	if row == nil {
		f.Errors["student"] = "Choose a student from the class."
		s.renderPaper(w, r, http.StatusUnprocessableEntity, a, f)
		return
	}

	var score *float64
	switch {
	case f.Score == "" && (row.Attempt == nil || row.Attempt.Score == nil):
		f.Errors["score"] = "Enter their score."
	case f.Score != "":
		v, err := strconv.ParseFloat(f.Score, 64)
		if err != nil || v < 0 || v > a.TotalMarks {
			f.Errors["score"] = fmt.Sprintf("Enter a score from 0 to %s.", strconv.FormatFloat(a.TotalMarks, 'f', -1, 64))
		} else {
			v = marking.Round2(v)
			score = &v
		}
	}

	var files []*multipart.FileHeader
	if r.MultipartForm != nil {
		files = r.MultipartForm.File["script"]
	}
	if len(files)+len(row.Pages) > maxScriptPages {
		f.Errors["script"] = fmt.Sprintf("A script can have up to %d pages.", maxScriptPages)
	}
	type page struct {
		kind string
		data []byte
	}
	var pages []page
	for _, fh := range files {
		if len(f.Errors) > 0 {
			break
		}
		data, kind, problem := readScriptPage(fh)
		if problem != "" {
			f.Errors["script"] = problem
			break
		}
		pages = append(pages, page{kind, data})
	}
	if len(f.Errors) > 0 {
		s.renderPaper(w, r, http.StatusUnprocessableEntity, a, f)
		return
	}

	at, err := s.store.SavePaperScore(r.Context(), store.Attempt{
		AssessmentID: a.ID, StudentUUID: row.Student.UUID, StudentName: row.Student.Name,
		RegNumber: row.Student.RegNumber, ClassUUID: a.ClassUUID,
	}, score)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	for _, p := range pages {
		if _, err := s.store.AddScriptPage(r.Context(), a.ID, at.ID, user.Sub, p.kind, p.data); err != nil {
			s.failErr(w, r, err)
			return
		}
	}
	slog.Info("paper score saved", "assessment", a.ID, "student", row.Student.UUID, "pages", len(pages), "by", user.Sub)
	notice := row.Student.Name + ": saved"
	if at.Score != nil {
		notice = fmt.Sprintf("%s: %s / %s", row.Student.Name,
			strconv.FormatFloat(*at.Score, 'f', -1, 64), strconv.FormatFloat(a.TotalMarks, 'f', -1, 64))
	}
	if len(pages) > 0 {
		notice += fmt.Sprintf(", %d %s added", len(pages), plural(len(pages), "page", "pages"))
	}
	back(w, r, here, notice+".")
}

// readScriptPage reads one uploaded page and checks it's a picture or PDF.
func readScriptPage(fh *multipart.FileHeader) ([]byte, string, string) {
	if fh.Size > store.MaxScriptPage {
		return nil, "", fh.Filename + " is over 10 MB. Take the photo at a lower size, or split the PDF."
	}
	file, err := fh.Open()
	if err != nil {
		return nil, "", "Couldn't read " + fh.Filename + "."
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, store.MaxScriptPage+1))
	if err != nil || len(data) > store.MaxScriptPage {
		return nil, "", fh.Filename + " is over 10 MB."
	}
	kind := http.DetectContentType(data)
	if i := strings.Index(kind, ";"); i > 0 {
		kind = kind[:i]
	}
	if !scriptTypes[kind] {
		return nil, "", fh.Filename + " isn't a photo (JPEG, PNG, WebP) or a PDF."
	}
	return data, kind, ""
}

func (s *Server) deletePaperPage(w http.ResponseWriter, r *http.Request, user *auth.User) {
	a, ok := s.loadPaper(w, r, user)
	if !ok {
		return
	}
	if err := s.store.DeleteScriptPage(r.Context(), a.ID, r.PathValue("page")); err != nil && !errors.Is(err, store.ErrNotFound) {
		s.failErr(w, r, err)
		return
	}
	back(w, r, "/assessments/"+a.ID+"/paper", "Page removed.")
}

// removePaperStudent takes a student's score and script off the assessment.
func (s *Server) removePaperStudent(w http.ResponseWriter, r *http.Request, user *auth.User) {
	a, ok := s.loadPaper(w, r, user)
	if !ok {
		return
	}
	at, err := s.store.Attempt(r.Context(), r.PathValue("attempt"))
	if err != nil || at.AssessmentID != a.ID {
		s.failErr(w, r, store.ErrNotFound)
		return
	}
	if err := s.store.DeleteAttempt(r.Context(), at.ID); err != nil {
		s.failErr(w, r, err)
		return
	}
	back(w, r, "/assessments/"+a.ID+"/paper", at.StudentName+"'s score and script removed.")
}
