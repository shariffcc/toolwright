// Package env checks a project's dotenv files: it compares .env (and
// .env.* variants) with the committed template (.env.example), warns when
// env files could leak through git, and scans staged files for secrets.
// Check only inspects; the one change it offers (installing a pre-commit
// hook) goes through a confirm.Plan.
package env

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/platform"
)

// Severity of a finding. Only SeverityProblem makes `tw env` exit with code 3.
type Severity string

// Severities.
const (
	SeverityProblem Severity = "problem"
	// SeverityWarning is a problem that does not fail the check in the
	// pre-commit hook (see Report.ForHook).
	SeverityWarning Severity = "warning"
	SeverityInfo    Severity = "info"
)

// Kind says what a finding is about; scripts can match on it.
type Kind string

// Finding kinds.
const (
	KindMissingKey   Kind = "missing_key"   // in the template, not in the env file
	KindExtraKey     Kind = "extra_key"     // in the env file, not in the template (info)
	KindEmptyValue   Kind = "empty_value"   // template key present but empty
	KindDuplicateKey Kind = "duplicate_key" // same key assigned twice in one file
	KindParseError   Kind = "parse_error"   // malformed line
	KindNotIgnored   Kind = "not_ignored"   // env file not covered by .gitignore
	KindTracked      Kind = "tracked"       // env file already committed/staged
	KindSecret       Kind = "secret"        // staged file contains a credential
	KindStagedEnv    Kind = "staged_env"    // an env file elsewhere in the repo is staged
	KindNoEnvFile    Kind = "no_env_file"   // template but no .env (normal in CI)
	KindNotGitRepo   Kind = "not_git_repo"  // git checks skipped
)

// Finding is one line of the report.
type Finding struct {
	Kind     Kind     `json:"kind"`
	Severity Severity `json:"severity"`
	// File is relative to Report.Dir (staged files outside Dir start with
	// "../"). Empty for findings about the directory as a whole.
	File    string `json:"file,omitempty"`
	Line    int    `json:"line,omitempty"`
	Key     string `json:"key,omitempty"`
	Message string `json:"message"`
	Fix     string `json:"fix,omitempty"` // a command or hint; never run by tw
}

// Role of a dotenv file.
type Role string

// File roles.
const (
	RoleTemplate Role = "template" // committed example (.env.example...)
	RoleEnv      Role = "env"      // real values; must stay out of git
)

// FileInfo describes one dotenv file found in Dir.
type FileInfo struct {
	Name string `json:"name"`
	Role Role   `json:"role"`
	Keys int    `json:"keys"` // distinct keys parsed
}

// Report is the result of Check.
type Report struct {
	Dir      string     `json:"dir"`
	Template string     `json:"template,omitempty"` // the template compared against
	Files    []FileInfo `json:"files"`
	Findings []Finding  `json:"findings"`
	Problems int        `json:"problems"`
}

// Failed reports whether any finding is a problem (exit code 3).
func (r Report) Failed() bool { return r.Problems > 0 }

// BlocksCommit reports whether a finding must stop a commit: a secret in a
// staged file, or an env file that is tracked or staged. Drift between .env
// and its template, or a missing ignore rule, never blocks a commit.
func (f Finding) BlocksCommit() bool {
	switch f.Kind {
	case KindSecret, KindTracked, KindStagedEnv:
		return true
	}
	return false
}

// ForHook is the report as the pre-commit hook judges it: problems that do
// not block a commit become warnings, so only leaks fail the check.
func (r Report) ForHook() Report {
	out := r
	out.Findings = make([]Finding, len(r.Findings))
	out.Problems = 0
	for i, f := range r.Findings {
		if f.Severity == SeverityProblem && !f.BlocksCommit() {
			f.Severity = SeverityWarning
		}
		if f.Severity == SeverityProblem {
			out.Problems++
		}
		out.Findings[i] = f
	}
	return out
}

// Deps are what env needs from the system.
type Deps struct {
	FS     platform.FS
	Runner platform.Runner // runs git
}

// templateNames in order of preference: the first one present is compared
// against. Any name ending in one of templateSuffixes is a template too
// (e.g. .env.production.example), so it is never flagged as a leak.
var (
	templateNames    = []string{".env.example", ".env.sample", ".env.template", ".env.dist"}
	templateSuffixes = []string{".example", ".sample", ".template", ".dist"}
	// Editor and tool leftovers that are not real env files.
	backupSuffixes = []string{".bak", "~", ".swp", ".orig"}
)

// dotenvFile is a file Check found, with its parsed content.
type dotenvFile struct {
	FileInfo
	entries   []Entry
	parseErrs ParseErrors
}

// Check inspects the dotenv files in dir (not recursive). The error is only
// for problems that prevent checking at all, such as dir not existing.
func Check(ctx context.Context, d Deps, dir string) (Report, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return Report{}, err
	}
	info, err := d.FS.Stat(abs)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return Report{}, apperr.Usage("%s does not exist", dir)
	case err != nil:
		return Report{}, err
	case !info.IsDir():
		return Report{}, apperr.Usage("%s is not a directory", dir)
	}

	r := Report{Dir: abs, Files: []FileInfo{}, Findings: []Finding{}}
	files, err := findFiles(d.FS, abs)
	if err != nil {
		return Report{}, err
	}

	var template *dotenvFile
	var envFiles []*dotenvFile
	for _, f := range files {
		r.Findings = append(r.Findings, parseFindings(f)...)
		r.Files = append(r.Files, f.FileInfo)
		switch {
		case f.Role == RoleEnv:
			envFiles = append(envFiles, f)
		case template == nil && slices.Contains(templateNames, f.Name):
			template = f
		}
	}
	if template == nil {
		// A suffix-only template (e.g. .env.local.example) is still better
		// than nothing when none of the standard names exist.
		for _, f := range files {
			if f.Role == RoleTemplate {
				template = f
				break
			}
		}
	}

	switch {
	case template != nil && len(envFiles) == 0:
		r.Template = template.Name
		r.Findings = append(r.Findings, Finding{
			Kind: KindNoEnvFile, Severity: SeverityInfo,
			Message: "no .env file (fine in CI)",
			Fix:     "cp " + template.Name + " .env",
		})
	case template != nil:
		r.Template = template.Name
		for _, f := range envFiles {
			r.Findings = append(r.Findings, compare(template, f)...)
		}
	case len(envFiles) == 0:
		r.Findings = append(r.Findings, Finding{
			Kind: KindNoEnvFile, Severity: SeverityInfo,
			Message: "no .env or .env.example files in this directory",
		})
	}

	gitFindings, err := gitChecks(ctx, d, abs, envFiles)
	if err != nil {
		return Report{}, err
	}
	r.Findings = append(r.Findings, gitFindings...)

	sortFindings(r.Findings)
	for _, f := range r.Findings {
		if f.Severity == SeverityProblem {
			r.Problems++
		}
	}
	return r, nil
}

// classify returns the role of a file name, or "" if it is not a dotenv file.
func classify(name string) Role {
	if name != ".env" && !strings.HasPrefix(name, ".env.") {
		return "" // also excludes .envrc (direnv)
	}
	for _, s := range backupSuffixes {
		if strings.HasSuffix(name, s) {
			return ""
		}
	}
	for _, s := range templateSuffixes {
		if strings.HasSuffix(name, s) {
			return RoleTemplate
		}
	}
	return RoleEnv
}

// findFiles lists and parses the dotenv files in dir, sorted by name.
func findFiles(fsys platform.FS, dir string) ([]*dotenvFile, error) {
	dirEntries, err := fsys.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []*dotenvFile
	for _, de := range dirEntries {
		role := classify(de.Name())
		if role == "" {
			continue
		}
		path := filepath.Join(dir, de.Name())
		// Stat (not de.IsDir) so a symlink to a directory is skipped too.
		if st, err := fsys.Stat(path); err != nil || st.IsDir() {
			continue
		}
		data, err := fsys.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", path, err)
		}
		entries, perr := Parse(data)
		f := &dotenvFile{FileInfo: FileInfo{Name: de.Name(), Role: role}, entries: entries}
		f.Keys = len(keySet(entries))
		// Malformed lines become findings, not a failure of the whole check.
		if !errors.As(perr, &f.parseErrs) && perr != nil {
			return nil, fmt.Errorf("parse %s: %w", path, perr)
		}
		out = append(out, f)
	}
	return out, nil
}

// keySet maps each key to its first entry.
func keySet(entries []Entry) map[string]Entry {
	m := make(map[string]Entry, len(entries))
	for _, e := range entries {
		if _, dup := m[e.Key]; !dup {
			m[e.Key] = e
		}
	}
	return m
}

// parseFindings reports malformed lines and duplicate keys in one file.
func parseFindings(f *dotenvFile) []Finding {
	var out []Finding
	for _, le := range f.parseErrs {
		out = append(out, Finding{
			Kind: KindParseError, Severity: SeverityProblem, File: f.Name, Line: le.Line,
			Message: le.Msg,
		})
	}
	first := map[string]int{}
	for _, e := range f.entries {
		if line, dup := first[e.Key]; dup {
			out = append(out, Finding{
				Kind: KindDuplicateKey, Severity: SeverityProblem, File: f.Name, Line: e.Line, Key: e.Key,
				Message: fmt.Sprintf("%s is already set on line %d", e.Key, line),
				Fix:     "keep only one " + e.Key + " line (loaders disagree on which one wins)",
			})
			continue
		}
		first[e.Key] = e.Line
	}
	return out
}

// compare reports how an env file differs from the template.
func compare(template, f *dotenvFile) []Finding {
	var out []Finding
	want, have := keySet(template.entries), keySet(f.entries)

	// Override files (.env.local, .env.production.local) are layered on top
	// of .env and usually set only a few keys, so a key missing there is
	// normal: report it as info instead of a problem.
	missingSeverity := SeverityProblem
	if strings.HasSuffix(f.Name, ".local") {
		missingSeverity = SeverityInfo
	}
	for key := range want {
		if _, ok := have[key]; !ok {
			out = append(out, Finding{
				Kind: KindMissingKey, Severity: missingSeverity, File: f.Name, Key: key,
				Message: fmt.Sprintf("%s is in %s but missing from %s", key, template.Name, f.Name),
				Fix:     fmt.Sprintf("add %s=... to %s", key, f.Name),
			})
		}
	}
	for key, e := range have {
		if _, ok := want[key]; !ok {
			out = append(out, Finding{
				Kind: KindExtraKey, Severity: SeverityInfo, File: f.Name, Line: e.Line, Key: key,
				Message: fmt.Sprintf("%s is not in %s", key, template.Name),
				Fix:     fmt.Sprintf("document it in %s", template.Name),
			})
			continue
		}
		if e.Value == "" {
			out = append(out, Finding{
				Kind: KindEmptyValue, Severity: SeverityProblem, File: f.Name, Line: e.Line, Key: key,
				Message: key + " is empty",
				Fix:     fmt.Sprintf("set a value for %s in %s", key, f.Name),
			})
		}
	}
	return out
}

// sortFindings makes output stable: Go map iteration order is random, so
// without this the same project could print findings in a different order
// on every run.
func sortFindings(list []Finding) {
	slices.SortFunc(list, func(a, b Finding) int {
		return cmp.Or(
			cmp.Compare(a.File, b.File),
			cmp.Compare(a.Line, b.Line),
			cmp.Compare(a.Kind, b.Kind),
			cmp.Compare(a.Key, b.Key),
		)
	})
}
