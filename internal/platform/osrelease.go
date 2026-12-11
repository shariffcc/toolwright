package platform

import (
	"bufio"
	"bytes"
	"strconv"
	"strings"
)

// OSRelease holds the fields of /etc/os-release that Toolwright uses.
type OSRelease struct {
	ID         string `json:"id"`          // "debian", "ubuntu"
	IDLike     string `json:"id_like"`     // "debian" on Ubuntu and derivatives
	VersionID  string `json:"version_id"`  // "12", "24.04"
	PrettyName string `json:"pretty_name"` // "Debian GNU/Linux 12 (bookworm)"
	Codename   string `json:"codename"`
}

// ReadOSRelease parses /etc/os-release (falling back to /usr/lib/os-release).
func ReadOSRelease(fsys FS) (OSRelease, error) {
	data, err := fsys.ReadFile("/etc/os-release")
	if err != nil {
		var err2 error
		if data, err2 = fsys.ReadFile("/usr/lib/os-release"); err2 != nil {
			return OSRelease{}, err
		}
	}
	return ParseOSRelease(data), nil
}

// ParseOSRelease parses KEY=value lines; values may be quoted.
func ParseOSRelease(data []byte) OSRelease {
	var r OSRelease
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		key, val, ok := strings.Cut(strings.TrimSpace(sc.Text()), "=")
		if !ok || strings.HasPrefix(key, "#") {
			continue
		}
		if uq, err := strconv.Unquote(val); err == nil {
			val = uq
		} else {
			val = strings.Trim(val, `'"`)
		}
		switch key {
		case "ID":
			r.ID = val
		case "ID_LIKE":
			r.IDLike = val
		case "VERSION_ID":
			r.VersionID = val
		case "PRETTY_NAME":
			r.PrettyName = val
		case "VERSION_CODENAME":
			r.Codename = val
		}
	}
	return r
}

// Supported reports whether this is a release Toolwright targets
// (Debian 12+, Ubuntu 22.04+), and a short reason when it is not.
func (r OSRelease) Supported() (bool, string) {
	major := func(v string) int {
		n, _ := strconv.Atoi(strings.SplitN(v, ".", 2)[0])
		return n
	}
	switch r.ID {
	case "debian":
		if major(r.VersionID) >= 12 || r.VersionID == "" { // testing/sid have no VERSION_ID
			return true, ""
		}
		return false, "Debian 12 or newer is required"
	case "ubuntu":
		if major(r.VersionID) >= 22 {
			return true, ""
		}
		return false, "Ubuntu 22.04 or newer is required"
	}
	if strings.Contains(r.IDLike, "debian") || strings.Contains(r.IDLike, "ubuntu") {
		return true, "Debian derivative: should work, not officially tested"
	}
	return false, "only Debian and Ubuntu are supported"
}
