package ssh

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/shariffcc/toolwright/internal/platform"
)

// Host is one "Host" block of ~/.ssh/config (or a file it includes).
type Host struct {
	Patterns      []string `json:"patterns"` // e.g. ["web", "web.example.com"]
	HostName      string   `json:"hostname,omitempty"`
	User          string   `json:"user,omitempty"`
	Port          string   `json:"port,omitempty"`
	IdentityFiles []string `json:"identity_files,omitempty"`
	ProxyJump     string   `json:"proxy_jump,omitempty"`
	File          string   `json:"file"`
	Line          int      `json:"line"`
}

// maxIncludeDepth bounds nested Include directives (OpenSSH allows 16).
const maxIncludeDepth = 8

// configReader parses ssh_config files, following Include.
type configReader struct {
	fs     platform.FS
	sshDir string // relative Include paths are relative to ~/.ssh
	hosts  []Host
	seen   map[string]bool // files already read: an Include loop stops here
}

// ParseConfig reads the hosts of an ssh_config file and the files it
// includes. Only Host blocks are listed: Match blocks depend on the
// connection and are skipped. A file that cannot be read is skipped.
func ParseConfig(fsys platform.FS, sshDir, path string) []Host {
	r := &configReader{fs: fsys, sshDir: sshDir, hosts: []Host{}, seen: map[string]bool{}}
	r.read(path, 0)
	return r.hosts
}

func (r *configReader) read(path string, depth int) {
	if depth > maxIncludeDepth || r.seen[path] {
		return
	}
	r.seen[path] = true
	data, err := r.fs.ReadFile(path)
	if err != nil {
		return
	}
	var cur *Host // the Host block being filled; nil outside one
	for i, line := range strings.Split(string(data), "\n") {
		key, args := configLine(line)
		if key == "" {
			continue
		}
		switch key {
		case "host":
			r.hosts = append(r.hosts, Host{Patterns: args, File: path, Line: i + 1})
			cur = &r.hosts[len(r.hosts)-1]
		case "match":
			cur = nil
		case "include":
			// r.hosts may grow (and move in memory) while the included
			// file is read, so remember the block by index, not pointer.
			idx := -1
			if cur != nil {
				idx = len(r.hosts) - 1
			}
			for _, pattern := range args {
				for _, f := range r.glob(pattern) {
					r.read(f, depth+1)
				}
			}
			cur = nil
			if idx >= 0 {
				cur = &r.hosts[idx]
			}
		default:
			if cur != nil && len(args) > 0 {
				setHostOption(cur, key, args)
			}
		}
	}
}

// setHostOption records the options tw shows. As in ssh, the first value
// given for an option wins.
func setHostOption(h *Host, key string, args []string) {
	switch key {
	case "hostname":
		if h.HostName == "" {
			h.HostName = args[0]
		}
	case "user":
		if h.User == "" {
			h.User = args[0]
		}
	case "port":
		if h.Port == "" {
			h.Port = args[0]
		}
	case "identityfile":
		h.IdentityFiles = append(h.IdentityFiles, args[0])
	case "proxyjump":
		if h.ProxyJump == "" {
			h.ProxyJump = args[0]
		}
	}
}

// configLine splits "Keyword args" or "Keyword=args" into the lower-cased
// keyword and its arguments (double quotes group words). Comments and
// blank lines give "".
func configLine(line string) (string, []string) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") {
		return "", nil
	}
	end := strings.IndexAny(line, " \t=")
	if end < 0 {
		return strings.ToLower(line), nil
	}
	key := strings.ToLower(line[:end])
	rest := strings.TrimLeft(line[end:], " \t")
	rest = strings.TrimPrefix(rest, "=")
	return key, splitArgs(rest)
}

// splitArgs splits on whitespace, keeping "quoted words" together.
func splitArgs(s string) []string {
	var args []string
	var cur strings.Builder
	inQuote, have := false, false
	for _, c := range s {
		switch {
		case c == '"':
			inQuote, have = !inQuote, true
		case (c == ' ' || c == '\t') && !inQuote:
			if have {
				args = append(args, cur.String())
				cur.Reset()
				have = false
			}
		default:
			cur.WriteRune(c)
			have = true
		}
	}
	if have {
		args = append(args, cur.String())
	}
	return args
}

// glob resolves an Include argument: "~/" is the home directory (the
// parent of ~/.ssh), a relative path is relative to ~/.ssh, and wildcards
// are allowed in the last path element only.
func (r *configReader) glob(pattern string) []string {
	switch {
	case strings.HasPrefix(pattern, "~/"):
		pattern = filepath.Join(filepath.Dir(r.sshDir), pattern[2:])
	case !filepath.IsAbs(pattern):
		pattern = filepath.Join(r.sshDir, pattern)
	}
	dir, name := filepath.Split(pattern)
	if !strings.ContainsAny(name, "*?[") {
		return []string{pattern}
	}
	entries, err := r.fs.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if ok, _ := filepath.Match(name, e.Name()); ok && !e.IsDir() {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	slices.Sort(out)
	return out
}
