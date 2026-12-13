package fsize

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// Safety checks shared by every command that deletes directories (tw disk,
// tw clean). The scan stays on one filesystem and never follows symlinks,
// but os.RemoveAll does neither, so these run right before each delete.

// mountInfoPath is a variable so tests can point it at a fixture.
var mountInfoPath = "/proc/self/mountinfo"

// MountsUnder returns the mount points at or below dir. Deleting dir would
// otherwise also wipe whatever is mounted inside it (a USB drive, an NFS or
// sshfs share, a bind mount), which the scan never measured.
func MountsUnder(dir string) ([]string, error) {
	data, err := os.ReadFile(mountInfoPath)
	if err != nil {
		return nil, fmt.Errorf("reading mount table: %w", err)
	}
	dir = filepath.Clean(dir)
	var out []string
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		// Fields: id parent major:minor root mountpoint options ...
		f := strings.Fields(sc.Text())
		if len(f) < 5 {
			continue
		}
		mp := unescapeMount(f[4])
		if mp == dir || Within(dir, mp) {
			out = append(out, mp)
		}
	}
	return out, sc.Err()
}

// unescapeMount decodes the octal escapes the kernel uses in mountinfo
// ("\040" for a space, "\011" tab, "\012" newline, "\134" backslash).
func unescapeMount(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// CheckAncestors guards against a path being swapped between the check and
// the delete: if any parent directory of p could be renamed or replaced by
// someone else, that person could redirect a delete (possibly running as
// root) somewhere else. Every ancestor must be a real directory (not a
// symlink), owned by root or one of owners, and not world-writable unless
// it has the sticky bit (like /tmp, where others can't rename entries
// they don't own).
func CheckAncestors(p string, owners ...uint32) error {
	p = filepath.Clean(p)
	for dir := filepath.Dir(p); ; dir = filepath.Dir(dir) {
		info, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("%s is not a plain directory", dir)
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			return fmt.Errorf("cannot read owner of %s", dir)
		}
		if st.Uid != 0 && !containsUID(owners, st.Uid) {
			return fmt.Errorf("%s is owned by another user (uid %d)", dir, st.Uid)
		}
		if perm := info.Mode(); perm&0o002 != 0 && perm&os.ModeSticky == 0 {
			return fmt.Errorf("%s is world-writable", dir)
		}
		if dir == "/" || dir == filepath.Dir(dir) {
			return nil
		}
	}
}

// OwnerOf returns the uid owning path (not following symlinks).
func OwnerOf(path string) (uint32, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return 0, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, fmt.Errorf("cannot read owner of %s", path)
	}
	return st.Uid, nil
}

func containsUID(list []uint32, uid uint32) bool {
	for _, u := range list {
		if u == uid {
			return true
		}
	}
	return false
}

// Within reports whether p is strictly inside dir.
func Within(dir, p string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, "../")
}

// euid is a variable so tests can pretend to run as root.
var euid = os.Geteuid

// SafeToRemove runs the checks above for a directory about to be deleted
// with os.RemoveAll: no mount points inside, and (when running as root) no
// ancestor that another user could swap. owners are the uids (besides root)
// trusted to own the ancestors, normally the owner of the user's home.
//
// The ancestor check only matters when tw has more privilege than whoever
// could swap a parent, i.e. under sudo. As a normal user it is skipped: many
// data drives (NTFS, exFAT) show every directory as world-writable, and the
// check would refuse every delete on them.
func SafeToRemove(p string, owners ...uint32) error {
	mounts, err := MountsUnder(p)
	if err != nil {
		return err
	}
	if len(mounts) > 0 {
		return fmt.Errorf("refusing to delete %s: %s is mounted inside it", p, mounts[0])
	}
	if euid() != 0 {
		return nil
	}
	if err := CheckAncestors(p, owners...); err != nil {
		return fmt.Errorf("refusing to delete %s: %w", p, err)
	}
	return nil
}
