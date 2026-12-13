package ssl

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/shariffcc/toolwright/internal/platform"
)

// DefaultPort is used when a target names no port.
const DefaultPort = 443

// Target is one endpoint to check.
type Target struct {
	Input   string `json:"input"`   // what the user typed, e.g. "https://Example.com/x"
	Host    string `json:"host"`    // lower-cased host name or IP, no brackets
	Port    int    `json:"port"`    // 1-65535
	Address string `json:"address"` // host:port, ready for net.Dial ("[::1]:8443" for IPv6)
}

// ParseTarget turns user input into a Target. Accepted forms:
//
//	example.com
//	example.com:8443
//	https://example.com[:port][/path]
//	example.com/path          (the path is ignored)
//	[::1]:8443, ::1           (IPv6, with or without brackets)
func ParseTarget(s string) (Target, error) {
	in := strings.TrimSpace(s)
	if in == "" {
		return Target{}, errors.New("empty target")
	}

	hostport := in
	if strings.Contains(in, "://") {
		u, err := url.Parse(in)
		if err != nil {
			return Target{}, fmt.Errorf("target %q: %w", in, err)
		}
		if !strings.EqualFold(u.Scheme, "https") {
			return Target{}, fmt.Errorf("target %q: only https:// URLs are supported", in)
		}
		hostport = u.Host
	} else if i := strings.IndexByte(hostport, '/'); i >= 0 {
		hostport = hostport[:i] // "example.com/path" -> "example.com"
	}

	host, portStr, err := splitHostPort(hostport)
	if err != nil {
		return Target{}, fmt.Errorf("target %q: %w", in, err)
	}
	if host == "" {
		return Target{}, fmt.Errorf("target %q: missing host", in)
	}

	port := DefaultPort
	if portStr != "" {
		port, err = strconv.Atoi(portStr)
		if err != nil || port < 1 || port > 65535 {
			return Target{}, fmt.Errorf("target %q: invalid port %q", in, portStr)
		}
	}

	host = strings.ToLower(host)
	return Target{
		Input: in,
		Host:  host,
		Port:  port,
		// JoinHostPort adds the [] around IPv6 addresses for us.
		Address: net.JoinHostPort(host, strconv.Itoa(port)),
	}, nil
}

// splitHostPort is net.SplitHostPort, but the port is optional.
// A port of "" means "not given".
func splitHostPort(s string) (host, port string, err error) {
	switch {
	case strings.HasPrefix(s, "["):
		// "[::1]" or "[::1]:8443"
		if strings.HasSuffix(s, "]") {
			return s[1 : len(s)-1], "", nil
		}
		return net.SplitHostPort(s)
	case strings.Count(s, ":") > 1:
		// Several colons and no brackets: a bare IPv6 address like "::1".
		if net.ParseIP(s) == nil {
			return "", "", fmt.Errorf("%q is not a valid IPv6 address (use [addr]:port)", s)
		}
		return s, "", nil
	case strings.Contains(s, ":"):
		return net.SplitHostPort(s)
	default:
		return s, "", nil
	}
}

// ParseTargets parses each string and stops at the first bad one.
func ParseTargets(in []string) ([]Target, error) {
	out := make([]Target, 0, len(in))
	for _, s := range in {
		t, err := ParseTarget(s)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, nil
}

// ReadDomainsFile reads one target per line. Blank lines and "#" comments
// (whole-line or trailing) are skipped. Entries are returned as written;
// pass them to ParseTargets.
func ReadDomainsFile(fsys platform.FS, path string) ([]string, error) {
	data, err := fsys.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read domains file: %w", err)
	}
	var domains []string
	// bufio.Scanner splits input into lines and handles both \n and \r\n.
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		line, _, _ := strings.Cut(sc.Text(), "#") // drop "# comment"
		if line = strings.TrimSpace(line); line != "" {
			domains = append(domains, line)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("read domains file %s: %w", path, err)
	}
	return domains, nil
}
