// Package history reads bash, zsh and fish history files and returns the
// commands deduplicated, newest first, fuzzy-filtered and with secrets
// redacted. Read-only. Paths and environment come in as inputs, so tests
// never touch the real home directory.
package history

import (
	"errors"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/shariffcc/toolwright/internal/redact"
)

// DefaultLimit is how many entries tw history shows without --limit.
const DefaultLimit = 50

// Shells tw reads.
const (
	Bash = "bash"
	Zsh  = "zsh"
	Fish = "fish"
)

// Source is one history file. Shell may be "" for $HISTFILE, whose format
// is then recognized from its content.
type Source struct {
	Shell   string `json:"shell"`
	Path    string `json:"path"`
	Entries int    `json:"entries"` // commands read from it (before dedupe)
}

// Entry is one command.
type Entry struct {
	Command string `json:"command"` // redacted when Redacted is true
	Shell   string `json:"shell"`
	// Time is when it ran; absent when the file has no timestamps (plain
	// bash and zsh history).
	Time     time.Time `json:"time,omitzero"`
	Redacted bool      `json:"redacted,omitempty"`
}

// Report is what Read returns.
type Report struct {
	Query   string   `json:"query,omitempty"`
	Matched int      `json:"matched"` // entries matching the query, before --limit
	Entries []Entry  `json:"entries"`
	Sources []Source `json:"sources"` // the files that were found
}

// Options filter the result.
type Options struct {
	Query  string   // fuzzy filter; "" keeps everything
	Limit  int      // at most this many entries; 0 = all
	Shells []string // only these shells; empty = all
}

// Deps is how the tool reads files.
type Deps struct {
	ReadFile func(name string) ([]byte, error)
}

// DefaultSources lists the history files to look for, in this order:
// $HISTFILE (format recognized from the content), ~/.bash_history,
// $ZDOTDIR/.zsh_history or ~/.zsh_history, ~/.histfile (zsh's
// new-user default), and $XDG_DATA_HOME/fish/fish_history or
// ~/.local/share/fish/fish_history. A path listed twice is read once.
func DefaultSources(home string, getenv func(string) string) []Source {
	var out []Source
	seen := map[string]bool{}
	add := func(shell, path string) {
		if path == "" || seen[path] {
			return
		}
		seen[path] = true
		out = append(out, Source{Shell: shell, Path: path})
	}
	if hf := getenv("HISTFILE"); hf != "" && filepath.IsAbs(hf) {
		add("", hf)
	}
	add(Bash, filepath.Join(home, ".bash_history"))
	zdot := getenv("ZDOTDIR")
	if zdot == "" {
		zdot = home
	}
	add(Zsh, filepath.Join(zdot, ".zsh_history"))
	add(Zsh, filepath.Join(home, ".histfile"))
	data := getenv("XDG_DATA_HOME")
	if data == "" {
		data = filepath.Join(home, ".local", "share")
	}
	add(Fish, filepath.Join(data, "fish", "fish_history"))
	return out
}

// Read parses the sources that exist and applies opts. Missing files are
// skipped; unreadable ones are a warning, and so is finding none at all.
func Read(d Deps, sources []Source, opts Options) (Report, []string) {
	var warnings []string
	var all []ordered
	rep := Report{Query: opts.Query, Sources: []Source{}, Entries: []Entry{}}
	for _, src := range sources {
		data, err := d.ReadFile(src.Path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			continue
		case err != nil:
			warnings = append(warnings, "cannot read "+src.Path+": "+err.Error())
			continue
		}
		if src.Shell == "" {
			src.Shell = sniff(data, src.Path)
		}
		if !wanted(src.Shell, opts.Shells) {
			continue
		}
		entries := Parse(src.Shell, data)
		src.Entries = len(entries)
		for i, e := range entries {
			all = append(all, ordered{Entry: e, source: len(rep.Sources), pos: i})
		}
		rep.Sources = append(rep.Sources, src)
	}
	if len(rep.Sources) == 0 && len(warnings) == 0 {
		paths := make([]string, len(sources))
		for i, s := range sources {
			paths[i] = s.Path
		}
		warnings = append(warnings, "no shell history found (looked in "+strings.Join(paths, ", ")+")")
	}

	entries := dedupe(newestFirst(redactAll(all)))
	entries = filter(entries, opts.Query)
	rep.Matched = len(entries)
	if opts.Limit > 0 && len(entries) > opts.Limit {
		entries = entries[:opts.Limit]
	}
	rep.Entries = append(rep.Entries, entries...)
	return rep, warnings
}

func wanted(shell string, shells []string) bool {
	if len(shells) == 0 {
		return true
	}
	for _, s := range shells {
		if s == shell {
			return true
		}
	}
	return false
}

// Parse reads one history file in the given shell's format.
func Parse(shell string, data []byte) []Entry {
	switch shell {
	case Zsh:
		return parseZsh(data)
	case Fish:
		return parseFish(data)
	default:
		return parseBash(data)
	}
}

// sniff recognizes $HISTFILE's format: fish's "- cmd:", zsh's extended
// ": <time>:<duration>;", or, for plain lines, zsh when the file name
// says so and bash otherwise.
func sniff(data []byte, path string) string {
	for _, line := range strings.SplitN(string(data), "\n", 20) {
		switch {
		case strings.HasPrefix(line, "- cmd: "):
			return Fish
		case zshExtended.MatchString(line):
			return Zsh
		}
	}
	if strings.Contains(filepath.Base(path), "zsh") {
		return Zsh
	}
	return Bash
}

// ordered remembers where an entry came from, for a stable sort.
type ordered struct {
	Entry
	source int // index in Report.Sources
	pos    int // position in its file
}

// redactAll hides secrets before anything else looks at the text, so the
// filter, the picker, --copy and --json all see the same redacted command
// (and a query cannot probe a secret's characters).
func redactAll(all []ordered) []ordered {
	for i := range all {
		all[i].Command, all[i].Redacted = redactSecrets(all[i].Command)
	}
	return all
}

// redactSecrets masks every match of the `tw env` secret patterns
// (redact.Secrets: AWS, GitHub, Slack, Google, Stripe keys and private key
// headers). It deliberately does not use redact.String, whose extra rules
// (password=, Bearer, URL query strings…) PLAN keeps for MCP and the audit
// log: here they would turn an ordinary `curl 'https://x/?page=2'` into a
// different command.
func redactSecrets(s string) (string, bool) {
	changed := false
	for _, p := range redact.Secrets {
		// Mask matches one at a time. The bound is only a safety net: the
		// mask itself never matches a pattern, so each round removes one.
		for range 1000 {
			m := p.FindString(s)
			if m == "" {
				break
			}
			s = strings.Replace(s, m, redact.Mask, 1)
			changed = true
		}
	}
	return s, changed
}

// newestFirst sorts by time, newest first. Entries without a time (plain
// bash and zsh files) come after every timed entry. Ties, including all
// untimed entries, are broken by position in the file (later is newer),
// then by source order.
func newestFirst(all []ordered) []ordered {
	sort.SliceStable(all, func(i, j int) bool {
		a, b := all[i], all[j]
		if !a.Time.Equal(b.Time) {
			return a.Time.After(b.Time)
		}
		if a.source == b.source {
			return a.pos > b.pos
		}
		return a.source < b.source
	})
	return all
}

// dedupe keeps the first (newest) occurrence of each command.
func dedupe(all []ordered) []Entry {
	seen := make(map[string]bool, len(all))
	out := make([]Entry, 0, len(all))
	for _, o := range all {
		if seen[o.Command] {
			continue
		}
		seen[o.Command] = true
		out = append(out, o.Entry)
	}
	return out
}

// filter keeps entries matching every word of query, case-insensitively.
// Entries where each word appears as is come first; entries where a word
// only matches fuzzily (its letters in order, "dcp" → "docker compose
// ps") come after them. Both groups stay newest first.
func filter(entries []Entry, query string) []Entry {
	words := strings.Fields(strings.ToLower(query))
	if len(words) == 0 {
		return entries
	}
	var exact, fuzzy []Entry
	for _, e := range entries {
		switch matchTier(words, strings.ToLower(e.Command)) {
		case 2:
			exact = append(exact, e)
		case 1:
			fuzzy = append(fuzzy, e)
		}
	}
	return append(exact, fuzzy...)
}

// matchTier is 2 when every word is a substring of s, 1 when every word
// at least matches as a subsequence, 0 otherwise.
func matchTier(words []string, s string) int {
	tier := 2
	for _, w := range words {
		switch {
		case strings.Contains(s, w):
		case subsequence(w, s):
			tier = 1
		default:
			return 0
		}
	}
	return tier
}

// subsequence reports whether every rune of q appears in s, in order.
// (internal/tools/proc has the same helper unexported; it is small enough
// to keep a copy rather than couple the two packages.)
func subsequence(q, s string) bool {
	rest := []rune(q)
	for _, r := range s {
		if len(rest) > 0 && r == rest[0] {
			rest = rest[1:]
		}
	}
	return len(rest) == 0
}
