package release

import (
	"bufio"
	"bytes"
	"context"
	"path/filepath"
	"strings"

	"github.com/shariffcc/toolwright/internal/platform"
)

// How tw was installed, which decides how to upgrade it.
const (
	MethodApt    = "apt"    // the .deb, with tw's APT repository configured
	MethodDeb    = "deb"    // the .deb, installed by install.sh or by hand
	MethodScript = "script" // install.sh's toolwright-only binary (/usr/bin/tw belonged to another program)
	MethodGo     = "go"     // go install, or a build from source
)

// Upgrade commands per method.
const (
	installScript  = "curl -fsSL https://raw.githubusercontent.com/shariffcc/toolwright/main/scripts/install.sh | sh"
	upgradeApt     = "sudo apt update && sudo apt install --only-upgrade toolwright"
	upgradeGo      = "go install github.com/shariffcc/toolwright/cmd/tw@latest"
	packageName    = "toolwright"
	dpkgInfoDir    = "/var/lib/dpkg/info"
	aptSourcesDir  = "/etc/apt/sources.list.d"
	scriptBinaryNm = "toolwright"
)

// Install says how this binary was installed and how to upgrade it.
type Install struct {
	Method     string `json:"method"`     // apt, deb, script or go
	Executable string `json:"executable"` // the binary's path, symlinks resolved
	Upgrade    string `json:"upgrade"`    // the command to run
}

// InstallDeps is how DetectInstall looks at the system.
type InstallDeps struct {
	FS     platform.FS
	Runner platform.Runner
}

// DetectInstall works out how the binary at exe (symlinks already
// resolved, e.g. /usr/bin/tw) was installed. It decides by package
// ownership, never by running the binary:
//
//  1. `dpkg -S <exe>` names the toolwright package, or, when dpkg cannot be
//     run, toolwright's file list in /var/lib/dpkg/info has exe: the .deb.
//     With tw's APT source configured that is "apt", otherwise "deb"
//     (install.sh or `apt install ./toolwright_*.deb`).
//  2. A binary named "toolwright" that no package owns is install.sh's
//     toolwright-only install.
//  3. Anything else: go install or a build from source.
func DetectInstall(ctx context.Context, d InstallDeps, exe string) Install {
	in := Install{Executable: exe}
	switch {
	case ownedByPackage(ctx, d, exe):
		in.Method, in.Upgrade = MethodDeb, installScript
		if hasAptSource(d.FS) {
			in.Method, in.Upgrade = MethodApt, upgradeApt
		}
	case filepath.Base(exe) == scriptBinaryNm:
		in.Method, in.Upgrade = MethodScript, installScript
	default:
		in.Method, in.Upgrade = MethodGo, upgradeGo
	}
	return in
}

// ownedByPackage asks dpkg, then falls back to reading its file lists.
func ownedByPackage(ctx context.Context, d InstallDeps, exe string) bool {
	if d.Runner != nil {
		if _, err := d.Runner.LookPath("dpkg"); err == nil {
			out, err := d.Runner.Output(ctx, platform.Cmd{
				Name: "dpkg", Args: []string{"-S", exe},
				Env:    []string{"LC_ALL=C"},
				Detach: true,
			})
			// dpkg -S exits 1 when no package owns the path: not owned.
			if err == nil {
				return dpkgSaysOurs(out)
			}
			return false
		}
	}
	return inDpkgList(d.FS, exe)
}

// dpkgSaysOurs reads `dpkg -S` output, "toolwright: /usr/bin/tw" (or
// "toolwright:amd64: /usr/bin/tw" on multi-arch systems).
func dpkgSaysOurs(out []byte) bool {
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		pkgs, _, ok := strings.Cut(sc.Text(), ": ")
		if !ok {
			continue
		}
		for _, p := range strings.Split(pkgs, ", ") {
			name, _, _ := strings.Cut(p, ":") // drop the :arch
			if name == packageName {
				return true
			}
		}
	}
	return false
}

// inDpkgList reads toolwright.list (or toolwright:<arch>.list), dpkg's
// list of the package's files.
func inDpkgList(fsys platform.FS, exe string) bool {
	if fsys == nil {
		return false
	}
	lists := []string{dpkgInfoDir + "/" + packageName + ".list"}
	if entries, err := fsys.ReadDir(dpkgInfoDir); err == nil {
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), packageName+":") && strings.HasSuffix(e.Name(), ".list") {
				lists = append(lists, dpkgInfoDir+"/"+e.Name())
			}
		}
	}
	for _, l := range lists {
		b, err := fsys.ReadFile(l)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(b), "\n") {
			if line == exe {
				return true
			}
		}
	}
	return false
}

// hasAptSource reports whether tw's APT repository is configured.
func hasAptSource(fsys platform.FS) bool {
	if fsys == nil {
		return false
	}
	for _, name := range []string{packageName + ".list", packageName + ".sources"} {
		if _, err := fsys.Stat(aptSourcesDir + "/" + name); err == nil {
			return true
		}
	}
	return false
}
