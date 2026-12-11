// Package ports lists listening (and optionally connected) TCP/UDP sockets
// with the owning process, user and docker container, and plans killing the
// process that holds a port.
package ports

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os/user"
	"slices"
	"strconv"
	"strings"

	"github.com/shariffcc/toolwright/internal/dockerx"
	"github.com/shariffcc/toolwright/internal/platform"
)

// Socket is one row of `tw ports`.
type Socket struct {
	Proto         string `json:"proto"` // tcp, tcp6, udp, udp6
	Address       string `json:"address"`
	Port          int    `json:"port"`
	RemoteAddress string `json:"remote_address,omitempty"`
	RemotePort    int    `json:"remote_port,omitempty"`
	State         string `json:"state"` // LISTEN, UNCONN (udp), ESTABLISHED, ...
	UID           int    `json:"uid"`
	User          string `json:"user"`
	PID           int    `json:"pid,omitempty"` // 0 = unknown (needs root)
	Process       string `json:"process,omitempty"`
	Command       string `json:"command,omitempty"`
	Container     string `json:"container,omitempty"`
}

// Listening reports whether the socket accepts new connections/datagrams.
func (s Socket) Listening() bool { return s.State == "LISTEN" || s.State == "UNCONN" }

// ContainerLister is the docker capability ports needs.
type ContainerLister interface {
	PublishedPorts(ctx context.Context) ([]dockerx.PublishedPort, error)
}

// Deps are the OS access points.
type Deps struct {
	FS         platform.FS
	Docker     ContainerLister // nil: skip container names
	LookupUser func(uid int) string
}

// Options filter the listing.
type Options struct {
	All  bool // include non-listening sockets (established, time-wait...)
	Port int  // 0 = any port
}

// Result is the data of `tw ports`.
type Result struct {
	Sockets []Socket `json:"sockets"`
	// HiddenProcesses counts processes whose sockets we couldn't attribute
	// because they belong to another user (run with sudo to see them).
	HiddenProcesses int `json:"hidden_processes"`
}

var procNetFiles = []string{"tcp", "tcp6", "udp", "udp6"}

// List returns sockets matching opts.
func List(ctx context.Context, d Deps, opts Options) (Result, []string, error) {
	var raws []rawSocket
	for _, name := range procNetFiles {
		data, err := d.FS.ReadFile("/proc/net/" + name)
		if errors.Is(err, fs.ErrNotExist) {
			continue // e.g. tcp6 when IPv6 is disabled
		}
		if err != nil {
			return Result{}, nil, fmt.Errorf("reading /proc/net/%s: %w", name, err)
		}
		parsed, err := parseProcNet(name, data)
		if err != nil {
			return Result{}, nil, err
		}
		raws = append(raws, parsed...)
	}

	// Keep only what was asked for before the (slower) process lookup.
	var keep []rawSocket
	want := map[uint64]bool{}
	for _, r := range raws {
		listening := r.state == "LISTEN" || r.state == "UNCONN"
		if (!opts.All && !listening) || (opts.Port != 0 && int(r.local.Port()) != opts.Port) {
			continue
		}
		keep = append(keep, r)
		if r.inode != 0 {
			want[r.inode] = true
		}
	}

	owners, hidden := socketOwners(d.FS, want)
	procCache := map[int]Process{}
	containers := publishedIndex(ctx, d.Docker)

	res := Result{Sockets: make([]Socket, 0, len(keep))}
	for _, r := range keep {
		s := Socket{
			Proto:   r.proto,
			Address: r.local.Addr().String(),
			Port:    int(r.local.Port()),
			State:   r.state,
			UID:     r.uid,
			User:    lookupUser(d, r.uid),
		}
		if r.remote.Port() != 0 {
			s.RemoteAddress, s.RemotePort = r.remote.Addr().String(), int(r.remote.Port())
		}
		if pid, ok := owners[r.inode]; ok {
			p, cached := procCache[pid]
			if !cached {
				p, _ = readProcess(d.FS, pid)
				procCache[pid] = p
			}
			s.PID, s.Process, s.Command = pid, p.Name, p.Command
		}
		if s.Listening() {
			s.Container = containers[containerKey(r.proto, s.Port)]
		}
		res.Sockets = append(res.Sockets, s)
	}

	slices.SortFunc(res.Sockets, func(a, b Socket) int {
		if a.Port != b.Port {
			return a.Port - b.Port
		}
		return strings.Compare(a.Proto, b.Proto)
	})

	var warnings []string
	unknown := 0
	for _, s := range res.Sockets {
		if s.PID == 0 {
			unknown++
		}
	}
	if unknown > 0 && hidden > 0 {
		res.HiddenProcesses = hidden
		warnings = append(warnings, fmt.Sprintf("%d socket(s) belong to processes of other users: run with sudo to see them", unknown))
	}
	return res, warnings, nil
}

func lookupUser(d Deps, uid int) string {
	if d.LookupUser != nil {
		return d.LookupUser(uid)
	}
	return strconv.Itoa(uid)
}

// SystemUserLookup resolves uids to names via /etc/passwd (cached).
func SystemUserLookup() func(int) string {
	cache := map[int]string{}
	return func(uid int) string {
		if name, ok := cache[uid]; ok {
			return name
		}
		name := strconv.Itoa(uid)
		if u, err := user.LookupId(name); err == nil {
			name = u.Username
		}
		cache[uid] = name
		return name
	}
}

func containerKey(proto string, port int) string {
	return strings.TrimSuffix(proto, "6") + "/" + strconv.Itoa(port)
}

// publishedIndex maps "tcp/8080" to a container name. Docker problems are
// ignored: container names are a nice-to-have.
func publishedIndex(ctx context.Context, docker ContainerLister) map[string]string {
	idx := map[string]string{}
	if docker == nil {
		return idx
	}
	pubs, err := docker.PublishedPorts(ctx)
	if err != nil {
		return idx
	}
	for _, p := range pubs {
		idx[p.Proto+"/"+strconv.Itoa(p.PublicPort)] = p.Container
	}
	return idx
}
