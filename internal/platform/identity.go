package platform

import (
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
)

// Identity says who tw is acting for. Under `sudo tw ...` the process runs as
// root, but user-scope paths (home, caches, config) must still point at the
// human who typed the command (PLAN.md §4 "Running under sudo").
type Identity struct {
	UID      int    `json:"uid"`
	IsRoot   bool   `json:"is_root"`
	SudoUser string `json:"sudo_user,omitempty"` // set when running via sudo
	Username string `json:"username"`            // effective human user
	Home     string `json:"home"`                // that user's home directory
}

// IdentityDeps are the OS lookups Identity needs. Passing functions in (instead
// of calling os.Getenv directly) lets tests simulate "running under sudo"
// without actually using sudo.
type IdentityDeps struct {
	Getuid func() int
	Getenv func(string) string
	Lookup func(username string) (*user.User, error)
	Home   func() (string, error)
}

// SystemIdentityDeps returns the real OS lookups.
func SystemIdentityDeps() IdentityDeps {
	return IdentityDeps{
		Getuid: os.Getuid,
		Getenv: os.Getenv,
		Lookup: user.Lookup,
		Home:   os.UserHomeDir,
	}
}

// CurrentIdentity resolves the effective user and home directory.
func CurrentIdentity(d IdentityDeps) (Identity, error) {
	id := Identity{UID: d.Getuid()}
	id.IsRoot = id.UID == 0

	if sudoUser := d.Getenv("SUDO_USER"); id.IsRoot && sudoUser != "" && sudoUser != "root" {
		u, err := d.Lookup(sudoUser)
		if err != nil {
			return id, fmt.Errorf("resolving SUDO_USER %q: %w", sudoUser, err)
		}
		id.SudoUser = sudoUser
		id.Username = u.Username
		id.Home = u.HomeDir
		return id, nil
	}

	home, err := d.Home()
	if err != nil {
		return id, fmt.Errorf("finding home directory: %w", err)
	}
	id.Home = home
	id.Username = d.Getenv("USER")
	if id.Username == "" {
		if u, err := d.Lookup(strconv.Itoa(id.UID)); err == nil {
			id.Username = u.Username
		}
	}
	return id, nil
}

// ConfigDir returns the user's config directory ($XDG_CONFIG_HOME or
// ~/.config). Under sudo, XDG_CONFIG_HOME belongs to root's environment, so it
// is ignored and the sudo user's ~/.config is used.
func (id Identity) ConfigDir(getenv func(string) string) string {
	if x := getenv("XDG_CONFIG_HOME"); x != "" && id.SudoUser == "" {
		return x
	}
	return filepath.Join(id.Home, ".config")
}

// StateDir returns $XDG_STATE_HOME or ~/.local/state (used for the audit log).
func (id Identity) StateDir(getenv func(string) string) string {
	if x := getenv("XDG_STATE_HOME"); x != "" && id.SudoUser == "" {
		return x
	}
	return filepath.Join(id.Home, ".local", "state")
}

// ExpandHome turns "~" or "~/x" into a path under id.Home.
func (id Identity) ExpandHome(p string) string {
	if p == "~" {
		return id.Home
	}
	if len(p) >= 2 && p[:2] == "~/" {
		return filepath.Join(id.Home, p[2:])
	}
	return p
}
