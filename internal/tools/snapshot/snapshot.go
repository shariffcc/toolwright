// Package snapshot holds the pure parts of `tw snapshot`: the saved model,
// the parsers for the few sources only snapshot reads (dpkg-query,
// /etc/passwd, /proc/mounts, systemctl list-unit-files), the diff and the
// file naming rules. Collecting the machine's state calls other tools and
// lives in internal/cli/snapshot.go.
package snapshot

import (
	"cmp"
	"slices"
	"time"
)

// FormatVersion is written into every snapshot file. A newer tw that
// changes the meaning of a field bumps it.
const FormatVersion = 1

// Section names, in the order they are shown and diffed.
const (
	SectionKernel     = "kernel"
	SectionPorts      = "ports"
	SectionPackages   = "packages"
	SectionServices   = "services"
	SectionJobs       = "jobs"
	SectionContainers = "containers"
	SectionMounts     = "mounts"
	SectionUsers      = "users"
)

// Sections lists every section in display order.
var Sections = []string{
	SectionKernel, SectionPorts, SectionPackages, SectionServices,
	SectionJobs, SectionContainers, SectionMounts, SectionUsers,
}

// Snapshot is one saved state of the machine. Only fields that should be
// compared are stored: no PIDs, uptimes, next run times, memory or
// container status text, so two snapshots a minute apart are equal.
type Snapshot struct {
	Format   int       `json:"format"`
	TakenAt  time.Time `json:"taken_at"`
	Name     string    `json:"name,omitempty"`
	Hostname string    `json:"hostname"`
	// AsRoot: root sees other users' crontabs and every process name, so
	// a root snapshot and a user snapshot differ without anything changing.
	AsRoot bool   `json:"as_root"`
	Kernel string `json:"kernel"`

	Ports      []Port      `json:"ports"`
	Packages   []Package   `json:"packages"`
	Services   []Service   `json:"services"`
	Jobs       []Job       `json:"jobs"`
	Containers []Container `json:"containers"`
	Mounts     []Mount     `json:"mounts"`
	Users      []User      `json:"users"`

	// Skipped lists the sections that could not be collected (no dpkg, no
	// systemd, no docker...). The diff ignores a section skipped on either
	// side, instead of reporting everything in it as removed.
	Skipped []string `json:"skipped,omitempty"`
}

// Port is a listening socket. Process is empty when tw could not see the
// owner (another user's process without root).
type Port struct {
	Proto   string `json:"proto"`
	Address string `json:"address"`
	Port    int    `json:"port"`
	Process string `json:"process,omitempty"`
}

// Package is an installed Debian package.
type Package struct {
	Name    string `json:"name"` // with ":arch" for a foreign architecture
	Version string `json:"version"`
}

// Service is a systemd system service.
type Service struct {
	Name    string `json:"name"`
	Enabled string `json:"enabled"` // enabled, disabled, static, masked, ... ("" when it has no unit file)
	State   string `json:"state"`   // active, inactive or failed
}

// Job is a cron job or a systemd timer.
type Job struct {
	Kind     string `json:"kind"`   // crontab, cron_folder or timer
	Source   string `json:"source"` // file:line, a script path, or the timer unit
	Schedule string `json:"schedule"`
	Command  string `json:"command"`
	User     string `json:"user,omitempty"`
}

// Container is a docker container.
type Container struct {
	Name  string `json:"name"`
	Image string `json:"image"`
	State string `json:"state"` // running, exited, paused, ...
}

// Mount is a mounted filesystem.
type Mount struct {
	Path   string `json:"path"`
	Device string `json:"device"`
	FSType string `json:"fstype"`
}

// User is an account with a login shell.
type User struct {
	Name  string `json:"name"`
	UID   int    `json:"uid"`
	Home  string `json:"home"`
	Shell string `json:"shell"`
}

// Skip marks a section as not collected.
func (s *Snapshot) Skip(section string) {
	if !slices.Contains(s.Skipped, section) {
		s.Skipped = append(s.Skipped, section)
	}
}

// Collected reports whether a section was collected.
func (s Snapshot) Collected(section string) bool {
	return !slices.Contains(s.Skipped, section)
}

// Normalize sorts every list and removes duplicates, so equal machines give
// byte-equal files and goldens stay stable. Nil lists become empty ones.
func (s *Snapshot) Normalize() {
	s.Ports = sortUnique(s.Ports, func(a, b Port) int {
		return cmp.Or(cmp.Compare(a.Proto, b.Proto), cmp.Compare(a.Address, b.Address),
			cmp.Compare(a.Port, b.Port), cmp.Compare(a.Process, b.Process))
	})
	s.Packages = sortUnique(s.Packages, func(a, b Package) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Version, b.Version))
	})
	s.Services = sortUnique(s.Services, func(a, b Service) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Enabled, b.Enabled), cmp.Compare(a.State, b.State))
	})
	s.Jobs = sortUnique(s.Jobs, func(a, b Job) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Source, b.Source), cmp.Compare(a.Command, b.Command),
			cmp.Compare(a.Schedule, b.Schedule), cmp.Compare(a.User, b.User))
	})
	s.Containers = sortUnique(s.Containers, func(a, b Container) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Image, b.Image), cmp.Compare(a.State, b.State))
	})
	s.Mounts = sortUnique(s.Mounts, func(a, b Mount) int {
		return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Device, b.Device), cmp.Compare(a.FSType, b.FSType))
	})
	s.Users = sortUnique(s.Users, func(a, b User) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.UID, b.UID))
	})
	slices.Sort(s.Skipped)
}

// sortUnique sorts list with compare and drops exact duplicates. It is
// generic ([T any]) so one function serves every section type.
func sortUnique[T any](list []T, compare func(a, b T) int) []T {
	if list == nil {
		return []T{}
	}
	slices.SortFunc(list, compare)
	return slices.CompactFunc(list, func(a, b T) bool { return compare(a, b) == 0 })
}
