package snapshot

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/shariffcc/toolwright/internal/systemd"
)

// DpkgFormat is the dpkg-query -f format ParseDpkg reads: name (with
// ":arch" only for a foreign architecture), version and status.
const DpkgFormat = "${binary:Package}\t${Version}\t${db:Status-Status}\n"

// ParseDpkg reads `dpkg-query -W -f=DpkgFormat`. Only installed packages
// count: removed ones whose config files are left ("config-files") don't.
func ParseDpkg(out []byte) []Package {
	var pkgs []Package
	for line := range strings.Lines(string(out)) {
		f := strings.Split(strings.TrimRight(line, "\n"), "\t")
		if len(f) != 3 || f[0] == "" || f[2] != "installed" {
			continue
		}
		pkgs = append(pkgs, Package{Name: f[0], Version: f[1]})
	}
	return pkgs
}

// noLogin are shells that refuse a login.
var noLogin = map[string]bool{
	"": true, "/usr/sbin/nologin": true, "/sbin/nologin": true, "/bin/false": true,
	"/usr/bin/false": true, "/bin/sync": true, "/usr/bin/sync": true,
}

// ParsePasswd returns the users of /etc/passwd that have a login shell.
// The comment (GECOS) field is not kept.
func ParsePasswd(data []byte) []User {
	var users []User
	for line := range strings.Lines(string(data)) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, ":")
		if len(f) != 7 || noLogin[f[6]] {
			continue
		}
		uid, err := strconv.Atoi(f[2])
		if err != nil {
			continue
		}
		users = append(users, User{Name: f[0], UID: uid, Home: f[5], Shell: f[6]})
	}
	return users
}

// pseudoFS are kernel and virtual filesystems: they say nothing about the
// machine's setup and some come and go on their own.
var pseudoFS = map[string]bool{
	"proc": true, "sysfs": true, "devtmpfs": true, "devpts": true, "securityfs": true,
	"cgroup": true, "cgroup2": true, "pstore": true, "efivarfs": true, "bpf": true,
	"debugfs": true, "tracefs": true, "configfs": true, "fusectl": true, "mqueue": true,
	"hugetlbfs": true, "autofs": true, "binfmt_misc": true, "nsfs": true, "rpc_pipefs": true,
	"selinuxfs": true, "fuse.gvfsd-fuse": true, "fuse.portal": true,
}

// volatileMountDirs hold mounts that appear and disappear by themselves:
// login sessions, containers, snap revisions.
var volatileMountDirs = []string{"/proc", "/sys", "/dev", "/run/user", "/run/docker", "/run/netns",
	"/var/lib/docker", "/var/lib/containerd", "/snap", "/var/snap", "/run/snapd"}

// ParseMounts reads /proc/mounts, keeping real filesystems: no kernel
// pseudo filesystems and nothing under the volatile folders above.
// Options are not kept (they change on remount, e.g. ro to rw, rarely
// worth a diff line).
func ParseMounts(data []byte) []Mount {
	var mounts []Mount
	for line := range strings.Lines(string(data)) {
		f := strings.Fields(line)
		if len(f) < 3 || pseudoFS[f[2]] {
			continue
		}
		path := unescapeMount(f[1])
		if volatileMount(path) {
			continue
		}
		mounts = append(mounts, Mount{Path: path, Device: unescapeMount(f[0]), FSType: f[2]})
	}
	return mounts
}

func volatileMount(path string) bool {
	for _, dir := range volatileMountDirs {
		if path == dir || strings.HasPrefix(path, dir+"/") {
			return true
		}
	}
	return false
}

// unescapeMount decodes the octal escapes the kernel uses in /proc/mounts
// ("\040" for a space).
func unescapeMount(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+4 <= len(s) { // a backslash and three octal digits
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

// UnitFile is one line of `systemctl list-unit-files --output=json`.
type UnitFile struct {
	Name  string
	State string // enabled, disabled, static, masked, indirect, generated, ...
}

// ParseUnitFiles decodes `systemctl list-unit-files --type=service
// --output=json`.
func ParseUnitFiles(data []byte) ([]UnitFile, error) {
	var raw []struct {
		UnitFile string `json:"unit_file"`
		State    string `json:"state"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parsing systemctl list-unit-files output: %w", err)
	}
	out := make([]UnitFile, 0, len(raw))
	for _, r := range raw {
		out = append(out, UnitFile{Name: r.UnitFile, State: r.State})
	}
	return out, nil
}

// MergeServices builds the services section from the installed unit files
// (stable: they change on install, enable or disable) and the loaded units
// (their runtime state).
//
// Every unit file is listed, except templates ("getty@.service"), with the
// state of its loaded unit or "inactive" when it is not loaded. A loaded
// unit without a unit file of its own (a template instance such as
// getty@tty1.service, or a transient unit) is listed only while it is
// active or failed: inactive ones are unloaded by systemd at any moment,
// which would show up as noise.
func MergeServices(files []UnitFile, units []systemd.Unit) []Service {
	state := map[string]string{}
	for _, u := range units {
		if u.Load == "not-found" {
			continue
		}
		state[u.Name] = serviceState(u.Active)
	}
	seen := map[string]bool{}
	var out []Service
	for _, f := range files {
		if strings.HasSuffix(f.Name, "@.service") {
			continue
		}
		st, ok := state[f.Name]
		if !ok {
			st = "inactive"
		}
		seen[f.Name] = true
		out = append(out, Service{Name: f.Name, Enabled: f.State, State: st})
	}
	for _, u := range units {
		if seen[u.Name] || u.Load == "not-found" {
			continue
		}
		if st := serviceState(u.Active); st != "inactive" {
			out = append(out, Service{Name: u.Name, State: st})
		}
	}
	return out
}

// serviceState maps systemd's ActiveState to three stable values: a unit
// starting or reloading counts as active, one stopping as inactive.
func serviceState(active string) string {
	switch active {
	case "active", "activating", "reloading", "refreshing":
		return "active"
	case "failed":
		return "failed"
	}
	return "inactive"
}

// EphemeralRange reads /proc/sys/net/ipv4/ip_local_port_range ("32768
// 60999"). The kernel's default is returned when it cannot be parsed.
func EphemeralRange(data []byte) (lo, hi int) {
	f := strings.Fields(string(data))
	if len(f) == 2 {
		l, err1 := strconv.Atoi(f[0])
		h, err2 := strconv.Atoi(f[1])
		if err1 == nil && err2 == nil && l > 0 && l <= h {
			return l, h
		}
	}
	return 32768, 60999
}
