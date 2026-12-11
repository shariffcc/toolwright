package ports

import (
	"errors"
	"io/fs"
	"path"
	"strconv"
	"strings"

	"github.com/shariffcc/toolwright/internal/platform"
)

// Process is what we know about a process holding a socket.
type Process struct {
	PID       int    `json:"pid"`
	PPID      int    `json:"ppid"`
	Name      string `json:"name"`    // from /proc/<pid>/comm
	Command   string `json:"command"` // from /proc/<pid>/cmdline, truncated
	StartTime uint64 `json:"-"`       // clock ticks since boot; detects PID reuse
}

// socketOwners maps socket inodes to the processes that hold them by reading
// the /proc/<pid>/fd/* symlinks ("socket:[12345]"). Processes of other users
// can't be inspected without root; those are counted in hidden.
func socketOwners(fsys platform.FS, want map[uint64]bool) (owners map[uint64]int, hidden int) {
	owners = map[uint64]int{}
	entries, err := fsys.ReadDir("/proc")
	if err != nil {
		return owners, 0
	}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue // not a process directory
		}
		fdDir := path.Join("/proc", e.Name(), "fd")
		fds, err := fsys.ReadDir(fdDir)
		if err != nil {
			if errors.Is(err, fs.ErrPermission) {
				hidden++
			}
			continue
		}
		for _, fd := range fds {
			target, err := fsys.Readlink(path.Join(fdDir, fd.Name()))
			if err != nil {
				continue
			}
			inode, ok := socketInode(target)
			if ok && want[inode] {
				if _, seen := owners[inode]; !seen {
					owners[inode] = pid
				}
			}
		}
		if len(owners) == len(want) {
			break // found every socket we were looking for
		}
	}
	return owners, hidden
}

// socketInode parses "socket:[12345]".
func socketInode(link string) (uint64, bool) {
	rest, ok := strings.CutPrefix(link, "socket:[")
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseUint(strings.TrimSuffix(rest, "]"), 10, 64)
	return n, err == nil
}

// readProcess reads name, command line, parent and start time of a process.
func readProcess(fsys platform.FS, pid int) (Process, error) {
	dir := path.Join("/proc", strconv.Itoa(pid))
	p := Process{PID: pid}

	stat, err := fsys.ReadFile(path.Join(dir, "stat"))
	if err != nil {
		return p, err
	}
	// /proc/<pid>/stat: "1234 (name with spaces) S 1 ...". The name can
	// contain spaces and parentheses, so split at the *last* ")".
	s := string(stat)
	if i := strings.LastIndexByte(s, ')'); i > 0 {
		if open := strings.IndexByte(s, '('); open >= 0 && open < i {
			p.Name = s[open+1 : i]
		}
		fields := strings.Fields(s[i+1:])
		// fields[0] is the state (field 3); ppid is field 4, starttime field 22.
		if len(fields) > 19 {
			p.PPID, _ = strconv.Atoi(fields[1])
			p.StartTime, _ = strconv.ParseUint(fields[19], 10, 64)
		}
	}
	if comm, err := fsys.ReadFile(path.Join(dir, "comm")); err == nil {
		p.Name = strings.TrimSpace(string(comm))
	}
	if cmd, err := fsys.ReadFile(path.Join(dir, "cmdline")); err == nil {
		p.Command = strings.TrimSpace(strings.ReplaceAll(string(cmd), "\x00", " "))
		if len(p.Command) > 200 {
			p.Command = p.Command[:200] + "…"
		}
	}
	return p, nil
}

// isKernelThread reports whether p is a kernel thread (pid 2 or a child of
// kthreadd), which must never be signalled.
func (p Process) isKernelThread() bool {
	return p.PID == 2 || p.PPID == 2
}
