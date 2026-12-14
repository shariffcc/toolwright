// Package release answers "is there a newer tw?" for `tw version --check`:
// it asks the GitHub releases API for the latest release, compares
// versions, and works out how this binary was installed so it can say how
// to upgrade. It runs only when the user asks; nothing checks in the
// background.
package release

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Where the latest release is asked for.
const (
	DefaultBaseURL = "https://api.github.com"
	Repo           = "shariffcc/toolwright"
	DefaultTimeout = 10 * time.Second
)

// ErrHTTP marks an answer from GitHub that is not a release (rate limit,
// no release yet): the network works, so this is not network_unavailable.
var ErrHTTP = errors.New("unexpected answer from GitHub")

// Latest is the newest published release.
type Latest struct {
	Version     string    `json:"version"` // without the leading "v"
	URL         string    `json:"url"`     // the release page
	PublishedAt time.Time `json:"published_at,omitzero"`
}

// Deps is how Fetch reaches GitHub; tests point BaseURL at httptest.
type Deps struct {
	BaseURL string       // "" = DefaultBaseURL
	Client  *http.Client // nil = a client with DefaultTimeout
}

// Fetch asks GitHub for the latest release. Transport errors (no network,
// DNS, timeout) are returned as they are, so the caller can report
// network_unavailable; a non-200 answer wraps ErrHTTP.
func Fetch(ctx context.Context, d Deps, userAgent string) (Latest, error) {
	base := strings.TrimSuffix(d.BaseURL, "/")
	if base == "" {
		base = DefaultBaseURL
	}
	client := d.Client
	if client == nil {
		client = &http.Client{Timeout: DefaultTimeout}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/repos/"+Repo+"/releases/latest", nil)
	if err != nil {
		return Latest{}, err
	}
	// GitHub rejects API requests without a User-Agent.
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, err := client.Do(req)
	if err != nil {
		return Latest{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return Latest{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return Latest{}, fmt.Errorf("%w: %s", ErrHTTP, resp.Status)
	}
	var rel struct {
		TagName     string    `json:"tag_name"`
		HTMLURL     string    `json:"html_url"`
		PublishedAt time.Time `json:"published_at"`
	}
	if err := json.Unmarshal(body, &rel); err != nil {
		return Latest{}, fmt.Errorf("%w: %w", ErrHTTP, err)
	}
	if _, ok := ParseVersion(rel.TagName); !ok {
		return Latest{}, fmt.Errorf("%w: latest release tag %q is not a version", ErrHTTP, rel.TagName)
	}
	return Latest{Version: strings.TrimPrefix(rel.TagName, "v"), URL: rel.HTMLURL, PublishedAt: rel.PublishedAt}, nil
}

// Version is a parsed semantic version: 1.2.3 or 1.2.3-rc.1.
type Version struct {
	Major, Minor, Patch int
	Pre                 string // "" for a release
}

// ParseVersion accepts "1.2.3", "v1.2.3", "1.2.3-rc.1" and Go
// pseudo-versions ("v1.2.4-0.20261212-abcdef"); build metadata (+...)
// is ignored. "dev" and other text are not versions.
func ParseVersion(s string) (Version, bool) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "v")
	s, _, _ = strings.Cut(s, "+")
	core, pre, _ := strings.Cut(s, "-")
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return Version{}, false
	}
	var nums [3]int
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return Version{}, false
		}
		nums[i] = n
	}
	return Version{Major: nums[0], Minor: nums[1], Patch: nums[2], Pre: pre}, true
}

// Compare returns -1, 0 or +1 as a is older than, equal to or newer than
// b, by semver rules: a pre-release is older than its release, and
// pre-release fields compare numerically when both are numbers.
func Compare(a, b Version) int {
	for _, d := range [][2]int{{a.Major, b.Major}, {a.Minor, b.Minor}, {a.Patch, b.Patch}} {
		if d[0] != d[1] {
			if d[0] < d[1] {
				return -1
			}
			return 1
		}
	}
	switch {
	case a.Pre == b.Pre:
		return 0
	case a.Pre == "":
		return 1
	case b.Pre == "":
		return -1
	}
	ap, bp := strings.Split(a.Pre, "."), strings.Split(b.Pre, ".")
	for i := 0; i < len(ap) && i < len(bp); i++ {
		if c := comparePreField(ap[i], bp[i]); c != 0 {
			return c
		}
	}
	switch {
	case len(ap) < len(bp):
		return -1
	case len(ap) > len(bp):
		return 1
	}
	return 0
}

func comparePreField(a, b string) int {
	an, aErr := strconv.Atoi(a)
	bn, bErr := strconv.Atoi(b)
	switch {
	case aErr == nil && bErr == nil:
		switch {
		case an < bn:
			return -1
		case an > bn:
			return 1
		}
		return 0
	case aErr == nil: // numbers sort before words
		return -1
	case bErr == nil:
		return 1
	}
	return strings.Compare(a, b)
}

// Status of this binary against the latest release.
const (
	StatusUpToDate = "up_to_date"
	StatusUpdate   = "update_available"
	StatusNewer    = "newer" // ahead of the latest release (a pre-release or a local build)
	StatusDev      = "dev"   // a development build: no version to compare
)

// Check is what `tw version --check` reports.
type Check struct {
	Current string  `json:"current"`
	Latest  Latest  `json:"latest"`
	Status  string  `json:"status"`
	Install Install `json:"install"`
}

// NewCheck builds the Check for this binary's version.
func NewCheck(current string, latest Latest, install Install) Check {
	c := Check{Current: strings.TrimPrefix(current, "v"), Latest: latest, Install: install}
	cur, ok := ParseVersion(current)
	lat, _ := ParseVersion(latest.Version)
	switch {
	case !ok:
		c.Status = StatusDev
	case Compare(cur, lat) < 0:
		c.Status = StatusUpdate
	case Compare(cur, lat) > 0:
		c.Status = StatusNewer
	default:
		c.Status = StatusUpToDate
	}
	return c
}
