// Package platform hides direct access to the operating system (files,
// commands, the current user) behind small interfaces, so tools can be
// unit-tested against fixtures and fakes instead of the real machine.
package platform

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// FS is the filesystem as tools see it. Paths are always absolute OS paths
// ("/proc/net/tcp", "/home/me/.env").
//
// Why an interface? A tool that takes an FS doesn't care whether it talks to
// the real disk or to a fixture tree in testdata/. In Go, any type that has
// these methods satisfies the interface automatically.
type FS interface {
	ReadFile(name string) ([]byte, error)
	ReadDir(name string) ([]fs.DirEntry, error)
	Stat(name string) (fs.FileInfo, error)
	Lstat(name string) (fs.FileInfo, error)
	Readlink(name string) (string, error)
	WriteFile(name string, data []byte, perm fs.FileMode) error
	// CreateExclusive writes a new file and fails with fs.ErrExist if
	// anything (even a dangling symlink) is already at name.
	CreateExclusive(name string, data []byte, perm fs.FileMode) error
	MkdirAll(name string, perm fs.FileMode) error
	RemoveAll(name string) error
}

// OSFS is the real filesystem. If Root is set, every path is resolved inside
// it: OSFS{Root: "testdata/fake-root"}.ReadFile("/proc/loadavg") reads
// "testdata/fake-root/proc/loadavg". Root "" means the real "/".
type OSFS struct {
	Root string
}

// Compile-time check that OSFS implements FS. If a method is missing, the
// build fails here with a clear message instead of somewhere far away.
var _ FS = OSFS{}

func (o OSFS) path(name string) string {
	if o.Root == "" {
		return name
	}
	return filepath.Join(o.Root, name)
}

// ReadFile reads a whole file.
func (o OSFS) ReadFile(name string) ([]byte, error) { return os.ReadFile(o.path(name)) }

// ReadDir lists a directory, sorted by name.
func (o OSFS) ReadDir(name string) ([]fs.DirEntry, error) { return os.ReadDir(o.path(name)) }

// Stat follows symlinks.
func (o OSFS) Stat(name string) (fs.FileInfo, error) { return os.Stat(o.path(name)) }

// Lstat does not follow symlinks.
func (o OSFS) Lstat(name string) (fs.FileInfo, error) { return os.Lstat(o.path(name)) }

// Readlink returns a symlink's target.
func (o OSFS) Readlink(name string) (string, error) { return os.Readlink(o.path(name)) }

// WriteFile creates or truncates a file.
func (o OSFS) WriteFile(name string, data []byte, perm fs.FileMode) error {
	return os.WriteFile(o.path(name), data, perm)
}

// CreateExclusive creates name with O_EXCL, so it never replaces or writes
// through an existing file or symlink, even one created after a check. If
// the write fails, the partial file is removed.
func (o OSFS) CreateExclusive(name string, data []byte, perm fs.FileMode) error {
	p := o.path(name)
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	cerr := f.Close()
	if werr != nil || cerr != nil {
		_ = os.Remove(p)
		return errors.Join(werr, cerr)
	}
	return nil
}

// MkdirAll creates a directory and any missing parents.
func (o OSFS) MkdirAll(name string, perm fs.FileMode) error {
	return os.MkdirAll(o.path(name), perm)
}

// RemoveAll deletes a file or directory tree.
func (o OSFS) RemoveAll(name string) error { return os.RemoveAll(o.path(name)) }
