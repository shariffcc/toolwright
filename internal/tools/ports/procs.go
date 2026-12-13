package ports

import (
	"errors"
	"io/fs"
	"path"
	"strconv"
	"strings"

	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/procfs"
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
	pr, err := procfs.Read(fsys, pid)
	if err != nil {
		return Process{PID: pid}, err
	}
	p := Process{PID: pid, PPID: pr.PPID, Name: pr.Name, Command: pr.Command, StartTime: pr.StartTicks}
	p.Command = procfs.CutCommand(p.Command, 200)
	return p, nil
}

// isKernelThread reports whether p is a kernel thread (pid 2 or a child of
// kthreadd), which must never be signalled.
func (p Process) isKernelThread() bool {
	return procfs.Proc{PID: p.PID, PPID: p.PPID}.IsKernelThread()
}
