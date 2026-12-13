// Package dockerx is a minimal Docker Engine API client that talks to the
// unix socket with the standard library's net/http. Toolwright needs only a
// handful of endpoints, so this avoids the very large official client module.
package dockerx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/shariffcc/toolwright/internal/apperr"
)

// DefaultSocket is where dockerd listens on Debian/Ubuntu.
const DefaultSocket = "/var/run/docker.sock"

// ErrUnavailable means there is no Docker daemon socket (Docker not installed
// or not running). Callers usually treat this as "skip docker items".
var ErrUnavailable = errors.New("docker is not available")

// Client talks to one Docker daemon.
type Client struct {
	socket string
	http   *http.Client
}

// SocketFromEnv returns the socket path from DOCKER_HOST (unix:// only) or
// the default socket.
func SocketFromEnv(getenv func(string) string) string {
	if h := getenv("DOCKER_HOST"); strings.HasPrefix(h, "unix://") {
		return strings.TrimPrefix(h, "unix://")
	}
	return DefaultSocket
}

// New returns a client for the daemon listening on socket.
func New(socket string) *Client {
	// The trick: a normal http.Client whose transport "dials" the unix
	// socket no matter which host the URL names. Requests then use a dummy
	// host, e.g. http://docker/containers/json.
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
	}
	return &Client{socket: socket, http: &http.Client{Transport: tr, Timeout: 30 * time.Second}}
}

// Socket returns the socket path.
func (c *Client) Socket() string { return c.socket }

// get performs a GET and decodes the JSON response into out.
func (c *Client) get(ctx context.Context, path string, query url.Values, out any) error {
	return c.do(ctx, http.MethodGet, path, query, out)
}

func (c *Client) do(ctx context.Context, method, path string, query url.Values, out any) error {
	return c.doWith(ctx, c.http, method, path, query, out)
}

// slow returns a client without the overall timeout, sharing the same
// transport (and so the same socket), for long operations such as prunes.
func (c *Client) slow() *http.Client {
	return &http.Client{Transport: c.http.Transport}
}

func (c *Client) doWith(ctx context.Context, hc *http.Client, method, path string, query url.Values, out any) error {
	u := "http://docker" + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, http.NoBody)
	if err != nil {
		return err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return c.dialErr(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		var body struct {
			Message string `json:"message"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&body)
		return fmt.Errorf("docker %s %s: %s (HTTP %d)", method, path, body.Message, resp.StatusCode)
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("docker %s %s: decoding response: %w", method, path, err)
	}
	return nil
}

// dialErr classifies connection errors: missing socket vs. no permission.
func (c *Client) dialErr(err error) error {
	switch {
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ECONNREFUSED):
		return fmt.Errorf("%w (%s)", ErrUnavailable, c.socket)
	case errors.Is(err, fs.ErrPermission):
		return apperr.Wrap(apperr.CodePermissionDenied, err,
			"no access to %s (add yourself to the docker group, or use sudo)", c.socket)
	}
	return err
}

// Version is the subset of GET /version that Toolwright shows.
type Version struct {
	Version    string `json:"Version"`
	APIVersion string `json:"ApiVersion"`
	Os         string `json:"Os"`
	Arch       string `json:"Arch"`
}

// Version returns the daemon version (also a cheap "is it reachable?" check).
func (c *Client) Version(ctx context.Context) (Version, error) {
	var v Version
	err := c.get(ctx, "/version", nil, &v)
	return v, err
}

// PublishedPort is a container port published on the host.
type PublishedPort struct {
	Container  string `json:"container"`
	Proto      string `json:"proto"` // tcp | udp
	PublicPort int    `json:"public_port"`
	IP         string `json:"ip"`
}

// PublishedPorts lists host ports published by running containers.
func (c *Client) PublishedPorts(ctx context.Context) ([]PublishedPort, error) {
	var containers []struct {
		Names []string `json:"Names"`
		Ports []struct {
			IP          string `json:"IP"`
			PrivatePort int    `json:"PrivatePort"`
			PublicPort  int    `json:"PublicPort"`
			Type        string `json:"Type"`
		} `json:"Ports"`
	}
	if err := c.get(ctx, "/containers/json", nil, &containers); err != nil {
		return nil, err
	}
	var out []PublishedPort
	for _, ct := range containers {
		name := ""
		if len(ct.Names) > 0 {
			name = strings.TrimPrefix(ct.Names[0], "/")
		}
		for _, p := range ct.Ports {
			if p.PublicPort == 0 {
				continue // exposed but not published
			}
			out = append(out, PublishedPort{Container: name, Proto: p.Type, PublicPort: p.PublicPort, IP: p.IP})
		}
	}
	return out, nil
}

// Network is one entry of GET /networks.
type Network struct {
	Name   string `json:"name"`
	Driver string `json:"driver"` // bridge, host, null, overlay, macvlan...
	Scope  string `json:"scope"`  // local or swarm
}

// Networks lists the daemon's networks, sorted by name.
func (c *Client) Networks(ctx context.Context) ([]Network, error) {
	var raw []struct {
		Name   string `json:"Name"`
		Driver string `json:"Driver"`
		Scope  string `json:"Scope"`
	}
	if err := c.get(ctx, "/networks", nil, &raw); err != nil {
		return nil, err
	}
	out := make([]Network, 0, len(raw))
	for _, r := range raw {
		out = append(out, Network{Name: r.Name, Driver: r.Driver, Scope: r.Scope})
	}
	slices.SortFunc(out, func(a, b Network) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}
