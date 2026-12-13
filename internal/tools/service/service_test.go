package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/systemd"
	"github.com/shariffcc/toolwright/internal/testutil"
)

// fakeSystemd answers from parsed fixtures: list-units comes from one
// capture, `show` blocks are looked up by Id (a unit the show fixture does
// not have is not-found, as systemctl reports it).
type fakeSystemd struct {
	units   []systemd.Unit
	blocks  map[string]systemd.Properties
	logs    []systemd.Entry
	listErr error
	queries []systemd.JournalQuery
}

func (f *fakeSystemd) ListUnits(context.Context, systemd.UnitQuery) ([]systemd.Unit, error) {
	return f.units, f.listErr
}

func (f *fakeSystemd) ShowMany(_ context.Context, units []string, _ ...string) ([]systemd.Properties, error) {
	out := make([]systemd.Properties, 0, len(units))
	for _, u := range units {
		if b, ok := f.blocks[u]; ok {
			out = append(out, b)
		} else {
			out = append(out, systemd.Properties{"Id": u, "LoadState": "not-found", "ActiveState": "inactive"})
		}
	}
	return out, nil
}

func (f *fakeSystemd) Journal(_ context.Context, q systemd.JournalQuery) ([]systemd.Entry, error) {
	f.queries = append(f.queries, q)
	return f.logs, nil
}

func fixtureSystemd(t *testing.T, image string) *fakeSystemd {
	t.Helper()
	fx := func(name string) []byte { return testutil.Fixture(t, "systemd/"+image+"/"+name) }
	units, err := systemd.ParseUnitsJSON(fx("list-units-json.json"))
	require.NoError(t, err)
	f := &fakeSystemd{units: units, blocks: map[string]systemd.Properties{}}
	for _, name := range []string{"show-all-services.txt", "show-multi.txt"} {
		for _, b := range systemd.ParseShowMany(fx(name)) {
			f.blocks[b["Id"]] = b
		}
	}
	// twloop.service only exists in the second capture: add it to the list.
	f.units = append(f.units, systemd.Unit{Name: "twloop.service"})
	f.logs = systemd.ParseJournalJSON(fx("journal-unit-json.json"))
	return f
}

func TestListOnRealOutput(t *testing.T) {
	for _, image := range testutil.FixtureImages {
		t.Run(image, func(t *testing.T) {
			f := fixtureSystemd(t, image)
			rep, warnings, err := List(context.Background(), Deps{Systemd: f}, false)
			require.NoError(t, err)
			assert.Empty(t, warnings)
			assert.True(t, rep.Available)
			assert.Equal(t, "system", rep.Scope)
			assert.Equal(t, 1, rep.Failed)
			assert.Equal(t, 1, rep.Restarting)
			require.Len(t, rep.Units, 2, "only services with problems")
			byName := map[string]Unit{}
			for _, u := range rep.Units {
				byName[u.Name] = u
			}
			assert.Equal(t, ProblemFailed, byName["twfail.service"].Problem)
			assert.Equal(t, "exit-code", byName["twfail.service"].Result)
			assert.Nil(t, byName["twfail.service"].MemoryBytes, "[not set]")
			assert.Equal(t, ProblemRestarting, byName["twloop.service"].Problem)

			all, _, err := List(context.Background(), Deps{Systemd: f}, true)
			require.NoError(t, err)
			assert.Equal(t, all.Total, len(all.Units))
			assert.Greater(t, all.Total, 5)
		})
	}
}

func TestManyRestartsIsAProblem(t *testing.T) {
	u := unitFrom(systemd.Properties{"Id": "web.service", "ActiveState": "active", "SubState": "running", "NRestarts": "4"})
	assert.Equal(t, ProblemRestarts, u.Problem)
	u = unitFrom(systemd.Properties{"Id": "web.service", "ActiveState": "active", "SubState": "running", "NRestarts": "3"})
	assert.Empty(t, u.Problem)
}

func TestListWithoutSystemdIsAWarning(t *testing.T) {
	f := &fakeSystemd{listErr: systemd.ErrUnavailable}
	rep, warnings, err := List(context.Background(), Deps{Systemd: f}, false)
	require.NoError(t, err)
	assert.False(t, rep.Available)
	assert.NotNil(t, rep.Units)
	require.Len(t, warnings, 1)
}

func TestShowWithLogs(t *testing.T) {
	f := fixtureSystemd(t, "debian-12")
	det, warnings, err := Show(context.Background(), Deps{Systemd: f, JournalReadable: true}, "twloop.service")
	require.NoError(t, err)
	assert.Empty(t, warnings)
	assert.Equal(t, "twloop.service", det.Unit.Name)
	assert.Equal(t, ProblemRestarting, det.Unit.Problem)
	assert.False(t, det.Unit.Since.IsZero())
	require.NotEmpty(t, det.Logs)
	assert.Equal(t, "twloop.service", det.Logs[0].Unit)
	require.Len(t, f.queries, 1)
	assert.Equal(t, []string{"twloop.service"}, f.queries[0].Units)
	assert.Equal(t, LogLines, f.queries[0].Lines)
}

func TestShowWithoutJournalAccessWarns(t *testing.T) {
	f := fixtureSystemd(t, "debian-12")
	det, warnings, err := Show(context.Background(), Deps{Systemd: f}, "cron.service")
	require.NoError(t, err)
	assert.Equal(t, "running", det.Unit.Sub)
	assert.NotNil(t, det.Unit.MemoryBytes)
	assert.Empty(t, det.Logs)
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0], "systemd-journal")
	assert.Empty(t, f.queries, "the journal is not even asked")
}

func TestShowUserUnitReadsOwnJournal(t *testing.T) {
	f := fixtureSystemd(t, "debian-12")
	_, warnings, err := Show(context.Background(), Deps{Systemd: f, User: true}, "cron.service")
	require.NoError(t, err)
	assert.Empty(t, warnings)
	require.Len(t, f.queries, 1)
	assert.Equal(t, []string{"cron.service"}, f.queries[0].UserUnits)
}

func TestShowOtherUsersUnitMatchesTheirUID(t *testing.T) {
	// Under sudo, --user-unit would match root's uid and find nothing.
	f := fixtureSystemd(t, "debian-12")
	_, _, err := Show(context.Background(), Deps{Systemd: f, User: true, OwnerUID: "1000"}, "cron.service")
	require.NoError(t, err)
	require.Len(t, f.queries, 1)
	assert.Empty(t, f.queries[0].UserUnits)
	assert.Equal(t, []string{
		"_SYSTEMD_USER_UNIT=cron.service", "_UID=1000", "+", "USER_UNIT=cron.service", "_UID=1000",
	}, f.queries[0].Matches)
}

func TestShowMissingUnit(t *testing.T) {
	_, _, err := Show(context.Background(), Deps{Systemd: fixtureSystemd(t, "debian-12")}, "nosuchunit.service")
	assert.ErrorIs(t, err, systemd.ErrNotFound)
}

func TestValidName(t *testing.T) {
	assert.NoError(t, ValidName("nginx"))
	assert.NoError(t, ValidName("user@1000.service"))
	for _, bad := range []string{"", "-x", "a b", "../x", "/etc/passwd", "ssh*", "ss?", "s[s]h", `ssh\x2d`} {
		assert.Error(t, ValidName(bad), bad)
	}
}

// A failed unit whose unit file was removed shows as not-found but failed:
// it still counts.
func TestFailedUnitWithoutUnitFileStillCounts(t *testing.T) {
	f := &fakeSystemd{
		units: []systemd.Unit{{Name: "old.service"}, {Name: "ref.service"}},
		blocks: map[string]systemd.Properties{
			"old.service": {"Id": "old.service", "LoadState": "not-found", "ActiveState": "failed", "SubState": "failed"},
			"ref.service": {"Id": "ref.service", "LoadState": "not-found", "ActiveState": "inactive", "SubState": "dead"},
		},
	}
	rep, _, err := List(context.Background(), Deps{Systemd: f}, false)
	require.NoError(t, err)
	assert.Equal(t, 1, rep.Total)
	assert.Equal(t, 1, rep.Failed)

	det, _, err := Show(context.Background(), Deps{Systemd: f, JournalReadable: true}, "old.service")
	require.NoError(t, err)
	assert.Equal(t, ProblemFailed, det.Unit.Problem)
	_, _, err = Show(context.Background(), Deps{Systemd: f}, "ref.service")
	assert.ErrorIs(t, err, systemd.ErrNotFound)
}

func TestAutoRestartQueuedIsRestarting(t *testing.T) {
	for _, sub := range []string{"auto-restart", "auto-restart-queued"} {
		u := unitFrom(systemd.Properties{"Id": "x.service", "ActiveState": "activating", "SubState": sub})
		assert.Equal(t, ProblemRestarting, u.Problem, sub)
	}
}
