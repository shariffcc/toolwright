// Package service reports systemd services that need attention (failed,
// restarting, restarted often) and the state of one service with its last
// log lines. Read-only.
package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/shariffcc/toolwright/internal/systemd"
)

// ManyRestarts is the NRestarts above which a running service is listed.
const ManyRestarts = 3

// LogLines is how many journal lines Show includes.
const LogLines = 10

// Problems a service can have.
const (
	ProblemFailed     = "failed"
	ProblemRestarting = "restarting"    // between automatic restarts
	ProblemRestarts   = "many_restarts" // restarted more than ManyRestarts times
)

// Systemd is the part of systemd.Client the service tool uses; tests pass
// a fake that answers with parsed fixtures.
type Systemd interface {
	ListUnits(ctx context.Context, q systemd.UnitQuery) ([]systemd.Unit, error)
	ShowMany(ctx context.Context, units []string, props ...string) ([]systemd.Properties, error)
	Journal(ctx context.Context, q systemd.JournalQuery) ([]systemd.Entry, error)
}

// Deps is how the tool reaches systemd.
type Deps struct {
	Systemd Systemd
	User    bool // the user manager's services instead of the system's
	// JournalReadable says whether the system journal can be read (root or
	// the adm/systemd-journal group). A user's own journal always can.
	JournalReadable bool
	// OwnerUID is set when User reaches another user's manager (tw runs
	// under sudo). journalctl --user-unit matches the caller's own uid, so
	// the logs are then selected by unit and uid explicitly.
	OwnerUID string
}

// Unit is one service.
type Unit struct {
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Load        string    `json:"load"`   // loaded, not-found, masked, ...
	Active      string    `json:"active"` // active, inactive, failed, activating, ...
	Sub         string    `json:"sub"`    // running, dead, exited, failed, auto-restart, ...
	Result      string    `json:"result"` // success, exit-code, signal, timeout, ...
	Restarts    int       `json:"restarts"`
	MainPID     int       `json:"main_pid"`          // 0 when not running
	MemoryBytes *int64    `json:"memory_bytes"`      // null when systemd does not track it
	Since       time.Time `json:"since,omitzero"`    // last state change
	Problem     string    `json:"problem,omitempty"` // failed, restarting or many_restarts
}

// Report is the result of `tw service` (the list).
type Report struct {
	Scope      string `json:"scope"`     // "system" or "user"
	Available  bool   `json:"available"` // false without systemd
	Total      int    `json:"total"`     // services in the scope
	Failed     int    `json:"failed"`
	Restarting int    `json:"restarting"`
	Units      []Unit `json:"units"` // with problems only, unless All
}

// Detail is the result of `tw service <name>`.
type Detail struct {
	Scope string          `json:"scope"`
	Unit  Unit            `json:"unit"`
	Logs  []systemd.Entry `json:"logs"` // oldest first; empty when the journal is not readable
}

// showProps are read for every service.
var showProps = []string{
	"Id", "Description", "LoadState", "ActiveState", "SubState", "Result",
	"NRestarts", "MainPID", "MemoryCurrent", "StateChangeTimestamp",
}

// List returns the services that need attention, or all with all. A
// machine without systemd gives a warning and an empty report.
func List(ctx context.Context, d Deps, all bool) (Report, []string, error) {
	rep := Report{Scope: scope(d), Units: []Unit{}}
	units, err := d.Systemd.ListUnits(ctx, systemd.UnitQuery{Type: "service", All: true})
	if systemd.IsUnavailable(err) {
		return rep, []string{"services skipped: " + err.Error()}, nil
	}
	if err != nil {
		return rep, nil, err
	}
	rep.Available = true
	names := make([]string, 0, len(units))
	for _, u := range units {
		names = append(names, u.Name)
	}
	// list-units has no restart count: one show call for all of them.
	props, err := d.Systemd.ShowMany(ctx, names, showProps...)
	if err != nil {
		return rep, nil, err
	}
	for _, p := range props {
		if gone(p) {
			continue // a unit something refers to, with no unit file
		}
		u := unitFrom(p)
		rep.Total++
		switch u.Problem {
		case ProblemFailed:
			rep.Failed++
		case ProblemRestarting:
			rep.Restarting++
		}
		if all || u.Problem != "" {
			rep.Units = append(rep.Units, u)
		}
	}
	return rep, nil, nil
}

// Show returns one service with its last log lines. A unit that does not
// exist is systemd.ErrNotFound.
func Show(ctx context.Context, d Deps, name string) (Detail, []string, error) {
	det := Detail{Scope: scope(d), Logs: []systemd.Entry{}}
	props, err := d.Systemd.ShowMany(ctx, []string{name}, showProps...)
	if err != nil {
		return det, nil, err
	}
	if gone(props[0]) {
		return det, nil, fmt.Errorf("%w: %s", systemd.ErrNotFound, name)
	}
	det.Unit = unitFrom(props[0])

	var warnings []string
	if !d.User && !d.JournalReadable {
		warnings = append(warnings, "log lines need root or the adm or systemd-journal group: run with sudo, "+
			"or `sudo usermod -aG systemd-journal $USER` and log in again")
		return det, warnings, nil
	}
	q := systemd.JournalQuery{Lines: LogLines}
	switch {
	case d.User && d.OwnerUID != "":
		// What journalctl --user-unit matches, with their uid: the service's
		// own output (_SYSTEMD_USER_UNIT) OR the user manager's messages
		// about it (USER_UNIT: "Failed with result ..."). "+" is OR.
		uid := "_UID=" + d.OwnerUID
		q.Matches = []string{
			"_SYSTEMD_USER_UNIT=" + det.Unit.Name, uid, "+", "USER_UNIT=" + det.Unit.Name, uid,
		}
	case d.User:
		q.UserUnits = []string{det.Unit.Name}
	default:
		q.Units = []string{det.Unit.Name}
	}
	logs, err := d.Systemd.Journal(ctx, q)
	if err != nil {
		// The state is the main answer; missing logs are only a warning.
		warnings = append(warnings, "reading the journal: "+err.Error())
		return det, warnings, nil
	}
	if logs != nil {
		det.Logs = logs
	}
	return det, warnings, nil
}

// gone reports a unit that does not exist: no unit file and not loaded.
// A unit that failed and whose file was then removed is "not-found" but
// still "failed", and still a problem to show.
func gone(p systemd.Properties) bool {
	return p["LoadState"] == "not-found" && p["ActiveState"] == "inactive"
}

// unitFrom turns `systemctl show` properties into a Unit and classifies it.
func unitFrom(p systemd.Properties) Unit {
	u := Unit{
		Name: p["Id"], Description: p["Description"], Load: p["LoadState"],
		Active: p["ActiveState"], Sub: p["SubState"], Result: p["Result"],
		Since: p.Time("StateChangeTimestamp"),
	}
	if n, ok := p.Int("NRestarts"); ok {
		u.Restarts = int(n)
	}
	if n, ok := p.Int("MainPID"); ok {
		u.MainPID = int(n)
	}
	if n, ok := p.Int("MemoryCurrent"); ok {
		u.MemoryBytes = &n
	}
	switch {
	case u.Active == "failed":
		u.Problem = ProblemFailed
	case strings.HasPrefix(u.Sub, "auto-restart"):
		// systemd waits RestartSec between attempts: ActiveState is then
		// "activating" and SubState "auto-restart" ("auto-restart-queued"
		// in systemd 254+, while the restart job waits to run).
		u.Problem = ProblemRestarting
	case u.Restarts > ManyRestarts:
		u.Problem = ProblemRestarts
	}
	return u
}

func scope(d Deps) string {
	if d.User {
		return "user"
	}
	return "system"
}

// ValidName rejects what cannot be a unit name, before it reaches systemctl
// (which gets it after "--" anyway).
func ValidName(name string) error {
	if name == "" || strings.ContainsAny(name, "/ \t\n") || strings.HasPrefix(name, "-") {
		return errors.New("not a unit name")
	}
	// systemctl show expands glob patterns: "ssh*" would quietly show
	// ssh.socket. tw service is about one named unit.
	if strings.ContainsAny(name, "*?[\\") {
		return fmt.Errorf("%q is a pattern, not a unit name: give the full name", name)
	}
	return nil
}
