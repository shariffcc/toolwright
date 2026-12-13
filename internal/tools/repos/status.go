package repos

import (
	"bufio"
	"bytes"
	"fmt"
	"strings"
)

// status is what `git status --porcelain=v2 --branch` tells us.
type status struct {
	OID          string // commit hash of HEAD, "" when the repo has no commits
	Branch       string // "" when detached
	Detached     bool
	Upstream     string // e.g. "origin/main"; "" if none is configured
	HasAB        bool   // ahead/behind known (upstream configured and its ref exists)
	Ahead        int
	Behind       int
	Changed      int // tracked files with changes (staged, unstaged, conflicted)
	Untracked    int
	HasCommits   bool
	UpstreamGone bool // upstream configured but its remote branch was deleted
}

// parseStatus parses porcelain v2 output. The format is documented in
// git-status(1) and is stable across git versions, unlike the human output.
//
//	# branch.oid <commit> | (initial)
//	# branch.head <branch> | (detached)
//	# branch.upstream <upstream>     (only if set)
//	# branch.ab +<ahead> -<behind>   (only if the upstream ref exists)
//	1 ... / 2 ... / u ...            changed, renamed, unmerged entries
//	? <path>                         untracked
func parseStatus(out []byte) (status, error) {
	var s status
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024) // allow long paths
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			continue
		}
		if !strings.HasPrefix(line, "# ") {
			switch line[0] {
			case '1', '2', 'u':
				s.Changed++
			case '?':
				s.Untracked++
			}
			continue
		}
		key, val, _ := strings.Cut(strings.TrimPrefix(line, "# "), " ")
		switch key {
		case "branch.oid":
			if val != "(initial)" {
				s.OID, s.HasCommits = val, true
			}
		case "branch.head":
			if val == "(detached)" {
				s.Detached = true
			} else {
				s.Branch = val
			}
		case "branch.upstream":
			s.Upstream = val
		case "branch.ab":
			// Sscanf reads "+3 -1" into two ints; the signs are part of the format.
			if _, err := fmt.Sscanf(val, "+%d -%d", &s.Ahead, &s.Behind); err != nil {
				return s, fmt.Errorf("unexpected branch.ab %q", val)
			}
			s.HasAB = true
		}
	}
	if err := sc.Err(); err != nil {
		return s, err
	}
	// git prints branch.upstream but no branch.ab when the upstream branch
	// no longer exists on the remote (deleted after a merge, then pruned).
	s.UpstreamGone = s.Upstream != "" && !s.HasAB
	return s, nil
}

// countLines counts non-empty lines, e.g. in `git stash list` output.
func countLines(out []byte) int {
	n := 0
	for line := range strings.SplitSeq(string(out), "\n") {
		if strings.TrimSpace(line) != "" {
			n++
		}
	}
	return n
}
