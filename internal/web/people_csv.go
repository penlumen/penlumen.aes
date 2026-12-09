package web

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/penlumen/penlumen.aes/internal/auth"
	"github.com/penlumen/penlumen.aes/internal/sms"
	"github.com/penlumen/penlumen.aes/internal/store"
)

// People in and out of Exams as CSV, one file per tab:
//
//	students: name, reg_number, class, pin
//	staff:    name, email, role, branches, password
//
// Export leaves pin and password empty (they're never shown again). On
// import, a row for someone already here (by reg number or email) updates
// them; anyone else is added. People from Penlumen School only take a new
// PIN or password: the rest changes there. Leaving pin or password empty
// keeps what they have (or, for someone new, means no sign-in yet).

const maxPeopleRows = 3000

var studentColumns = []string{"name", "reg_number", "class", "pin"}
var staffColumns = []string{"name", "email", "role", "branches", "password"}

// peopleBack is the People tab (with its class filter and search) to go
// back to.
func peopleBack(tab, branch, class, q string) string {
	u := "/people?tab=" + tab
	if branch != "" {
		u += "&branch=" + url.QueryEscape(branch)
	}
	if class != "" {
		u += "&class=" + url.QueryEscape(class)
	}
	if q != "" {
		u += "&q=" + url.QueryEscape(q)
	}
	return u
}

// pickBranch is the branch filter, if it names one of the school's
// branches (and there's more than one).
func pickBranch(branch string, bs []sms.Branch) string {
	if len(bs) < 2 {
		return ""
	}
	for _, b := range bs {
		if b.UUID == branch {
			return branch
		}
	}
	return ""
}

// classBranches maps each class to its branch.
func classBranches(classes []store.Class) map[string]string {
	out := map[string]string{}
	for _, c := range classes {
		out[c.UUID] = c.BranchUUID
	}
	return out
}

// inBranch: a student is in their class's branch; staff are in theirs, or
// every branch when they have none.
func inBranch(p store.Person, branch string, classBranch map[string]string) bool {
	if branch == "" {
		return true
	}
	if p.IsStudent() {
		return classBranch[p.ClassUUID] == branch
	}
	return len(p.BranchUUIDs) == 0 || slices.Contains(p.BranchUUIDs, branch)
}

// branchLabel names a person's branch(es) for the People list.
func branchLabel(p store.Person, classBranch, names map[string]string) string {
	if p.IsStudent() {
		return names[classBranch[p.ClassUUID]]
	}
	var bs []string
	for _, id := range p.BranchUUIDs {
		if n := names[id]; n != "" {
			bs = append(bs, n)
		}
	}
	if len(p.BranchUUIDs) == 0 || len(bs) == len(names) {
		return "All branches"
	}
	return strings.Join(bs, ", ")
}

// matches is the People page's search: name, reg number or email.
func matches(p store.Person, q string) bool {
	q = strings.ToLower(strings.TrimSpace(q))
	return q == "" || strings.Contains(strings.ToLower(p.Name), q) ||
		strings.Contains(strings.ToLower(p.RegNumber), q) || strings.Contains(strings.ToLower(p.Email), q)
}

func roleLabel(p store.Person) string {
	switch {
	case p.Role == "admin":
		return "administrator"
	case p.Position == "administrative":
		return "administrative"
	}
	return "teacher"
}

func (s *Server) exportPeople(w http.ResponseWriter, r *http.Request, user *auth.User) {
	ctx := r.Context()
	students := r.URL.Query().Get("tab") != "staff"
	class, q := r.URL.Query().Get("class"), r.URL.Query().Get("q")
	if !students {
		class = ""
	}
	people, err := s.store.People(ctx, students, class)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	classes, err := s.store.Classes(ctx)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	school, err := s.dir.School(ctx)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	classNames, branches := map[string]string{}, branchNames(school.Branches)
	for _, c := range classes {
		classNames[c.UUID] = c.Name
	}
	branch, classBranch := pickBranch(r.URL.Query().Get("branch"), school.Branches), classBranches(classes)

	name := "staff"
	if students {
		name = "students"
		if c := classNames[class]; c != "" {
			name = c + " students"
		}
	}
	if branch != "" {
		name = branches[branch] + " " + name
	}
	sendCSV(w, slug(name)+".csv")
	cw := csv.NewWriter(w)
	if students {
		cw.Write(studentColumns)
	} else {
		cw.Write(staffColumns)
	}
	for _, p := range people {
		if !matches(p, q) || !inBranch(p, branch, classBranch) {
			continue
		}
		if students {
			cw.Write([]string{p.Name, strings.ToUpper(p.RegNumber), classNames[p.ClassUUID], ""})
			continue
		}
		var bs []string
		for _, id := range p.BranchUUIDs {
			if n := branches[id]; n != "" {
				bs = append(bs, n)
			}
		}
		cw.Write([]string{p.Name, p.Email, roleLabel(p), strings.Join(bs, "; "), ""})
	}
	cw.Flush()
	if err := cw.Error(); err != nil {
		slog.Error("export people", "error", err)
	}
}

var nonAlnum = regexp.MustCompile(`[^a-z0-9]+`)

// bom starts files saved by Excel as "CSV UTF-8".
const bom = "\uFEFF"

// columnFor maps a header (in any case, with spaces or underscores) to one
// of the columns, allowing a few other names people use.
func columnFor(h string) string {
	h = strings.Trim(nonAlnum.ReplaceAllString(strings.ToLower(strings.TrimSpace(strings.TrimPrefix(h, bom))), "_"), "_")
	switch h {
	case "full_name", "student", "student_name", "staff_name":
		return "name"
	case "reg", "reg_no", "regno", "registration_number", "reg_number", "admission_number", "admission_no":
		return "reg_number"
	case "class_name":
		return "class"
	case "email_address", "e_mail":
		return "email"
	case "position", "type":
		return "role"
	case "branch":
		return "branches"
	case "pin_code":
		return "pin"
	}
	return h
}

type importOutcome struct {
	added, updated, unchanged int
	errs                      []string
}

func (o *importOutcome) fail(line int, msg string) {
	o.errs = append(o.errs, fmt.Sprintf("row %d: %s", line, msg))
}

func (s *Server) importPeople(w http.ResponseWriter, r *http.Request, user *auth.User) {
	ctx := r.Context()
	r.Body = http.MaxBytesReader(w, r.Body, maxUpload+4096)
	if err := r.ParseMultipartForm(maxUpload); err != nil {
		back(w, r, "/people", "Choose a CSV file of up to 1 MB.")
		return
	}
	students := r.PostFormValue("tab") != "staff"
	tab := "staff"
	if students {
		tab = "students"
	}
	here := peopleBack(tab, r.PostFormValue("branch"), r.PostFormValue("class"), r.PostFormValue("q"))
	file, _, err := r.FormFile("file")
	if err != nil {
		back(w, r, here, "Choose a CSV file to import.")
		return
	}
	defer file.Close()

	cr := csv.NewReader(file)
	cr.FieldsPerRecord = -1
	cr.TrimLeadingSpace = true
	header, err := cr.Read()
	if err != nil {
		back(w, r, here, "That file is empty or isn't a CSV file.")
		return
	}
	col := map[string]int{}
	for i, h := range header {
		if c := columnFor(h); c != "" {
			if _, seen := col[c]; !seen {
				col[c] = i
			}
		}
	}
	need := []string{"name", "email"}
	if students {
		need = []string{"name", "reg_number", "class"}
	}
	for _, c := range need {
		if _, ok := col[c]; !ok {
			back(w, r, here, fmt.Sprintf("The file needs a %q column. Export the %s to get the columns.", c, tab))
			return
		}
	}

	classes, err := s.store.Classes(ctx)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	school, err := s.dir.School(ctx)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	// Classes by name: in the branch picked on the page, if one is. Without
	// one, a name used in more than one branch can't be told apart ("").
	branch := pickBranch(r.PostFormValue("branch"), school.Branches)
	classByName := map[string]string{}
	for _, c := range classes {
		if branch != "" && c.BranchUUID != branch {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(c.Name))
		if _, dup := classByName[key]; dup {
			classByName[key] = ""
		} else {
			classByName[key] = c.UUID
		}
	}
	branchByName, allBranches := map[string]string{}, []string{}
	for _, b := range school.Branches {
		branchByName[strings.ToLower(strings.TrimSpace(b.Name))] = b.UUID
		allBranches = append(allBranches, b.UUID)
	}
	// Hashing is slow on purpose: the same PIN on many rows is hashed once.
	hashes := map[string]string{}
	hashOf := func(secret string) (string, error) {
		if h, ok := hashes[secret]; ok {
			return h, nil
		}
		h, err := hashSecret(secret)
		hashes[secret] = h
		return h, err
	}

	var out importOutcome
	seen := map[string]int{}
	line := 1
	for {
		rec, err := cr.Read()
		line++
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			out.fail(line, "couldn't be read")
			continue
		}
		get := func(c string) string {
			if i, ok := col[c]; ok && i < len(rec) {
				return strings.TrimSpace(rec[i])
			}
			return ""
		}
		if strings.Join(rec, "") == "" {
			continue // a blank line
		}
		if line-1 > maxPeopleRows {
			out.fail(line, fmt.Sprintf("only %d people can be imported at a time; import the rest in another file", maxPeopleRows))
			break
		}

		p := store.Person{Name: get("name"), Role: "student"}
		secret := get("pin")
		signIn := ""
		if students {
			p.RegNumber = strings.ToUpper(get("reg_number"))
			signIn = p.RegNumber
		} else {
			secret = get("password")
			p.Email = get("email")
			signIn = p.Email
		}
		key := store.SignInName(signIn)
		if first, dup := seen[key]; dup && key != "" {
			out.fail(line, fmt.Sprintf("%s is also on row %d", signIn, first))
			continue
		}
		seen[key] = line

		// Checks that apply to everyone.
		if students {
			if p.RegNumber == "" {
				out.fail(line, "give their reg number")
				continue
			}
			if secret != "" && !pinPattern.MatchString(secret) {
				out.fail(line, "a PIN is 4 to 8 digits")
				continue
			}
		} else {
			if !strings.Contains(p.Email, "@") {
				out.fail(line, "give their email address")
				continue
			}
			if secret != "" && len(secret) < MinPassword {
				out.fail(line, fmt.Sprintf("a password is at least %d characters", MinPassword))
				continue
			}
		}

		old, _, err := s.store.PersonFor(ctx, students, signIn)
		exists := err == nil
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			s.failErr(w, r, err)
			return
		}

		// From Penlumen School: only the PIN or password changes here.
		if exists && old.Source != store.SourceLocal {
			if secret == "" {
				out.unchanged++
				continue
			}
			h, err := hashOf(secret)
			if err == nil {
				err = s.store.SetPassword(ctx, old.UUID, h)
			}
			if err != nil {
				s.failErr(w, r, err)
				return
			}
			out.updated++
			continue
		}

		// Added here (or new): every column counts.
		if p.Name == "" {
			out.fail(line, "give their name")
			continue
		}
		if students {
			cls := get("class")
			id, ok := classByName[strings.ToLower(cls)]
			if ok && id == "" {
				out.fail(line, fmt.Sprintf("more than one branch has a class called %q; pick the branch on the People page, then import", cls))
				continue
			}
			p.ClassUUID = id
			if p.ClassUUID == "" {
				out.fail(line, fmt.Sprintf("there's no class called %q; add it on the Classes tab first", cls))
				continue
			}
		} else {
			switch strings.ToLower(get("role")) {
			case "admin", "administrator":
				p.Role = "admin"
			case "administrative", "administrative staff":
				p.Role, p.Position = "staff", "administrative"
			case "", "teacher", "academic", "staff":
				p.Role, p.Position = "staff", "academic"
			default:
				out.fail(line, "role is teacher, administrative or administrator")
				continue
			}
			if exists && old.UUID == user.Sub && p.Role != "admin" {
				out.fail(line, "you can't take away your own administrator role")
				continue
			}
			p.BranchUUIDs = nil
			bad := ""
			for _, b := range strings.FieldsFunc(get("branches"), func(r rune) bool { return r == ';' || r == ',' }) {
				id := branchByName[strings.ToLower(strings.TrimSpace(b))]
				if id == "" {
					bad = strings.TrimSpace(b)
					break
				}
				p.BranchUUIDs = append(p.BranchUUIDs, id)
			}
			if bad != "" {
				out.fail(line, fmt.Sprintf("there's no branch called %q", bad))
				continue
			}
			if len(p.BranchUUIDs) == 0 {
				p.BranchUUIDs = allBranches // blank: every branch
			}
		}

		hash := ""
		if secret != "" {
			if hash, err = hashOf(secret); err != nil {
				s.failErr(w, r, err)
				return
			}
		}
		if exists {
			p.UUID = old.UUID
			if err := s.store.UpdatePerson(ctx, p); err != nil {
				if errors.Is(err, store.ErrTaken) {
					out.fail(line, "someone else signs in with that")
					continue
				}
				s.failErr(w, r, err)
				return
			}
			if hash != "" {
				if err := s.store.SetPassword(ctx, p.UUID, hash); err != nil {
					s.failErr(w, r, err)
					return
				}
			}
			out.updated++
			continue
		}
		if _, err := s.store.AddPerson(ctx, p, hash); err != nil {
			if errors.Is(err, store.ErrTaken) {
				out.fail(line, "someone else signs in with that")
				continue
			}
			s.failErr(w, r, err)
			return
		}
		out.added++
	}

	slog.Info("people imported", "tab", tab, "added", out.added, "updated", out.updated, "errors", len(out.errs), "by", user.Sub)
	notice := fmt.Sprintf("Imported: %d added, %d updated", out.added, out.updated)
	if out.unchanged > 0 {
		notice += fmt.Sprintf(", %d from Penlumen School unchanged", out.unchanged)
	}
	notice += "."
	if len(out.errs) > 0 {
		shown := out.errs
		if len(shown) > 5 {
			shown = shown[:5]
		}
		notice += fmt.Sprintf(" %d %s skipped (%s", len(out.errs), plural(len(out.errs), "row was", "rows were"), strings.Join(shown, "; "))
		if len(out.errs) > len(shown) {
			notice += fmt.Sprintf("; and %d more", len(out.errs)-len(shown))
		}
		notice += "). Fix them and import the file again: rows already in are updated, not added twice."
	}
	back(w, r, here, notice)
}
