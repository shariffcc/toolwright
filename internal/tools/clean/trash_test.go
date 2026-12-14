package clean

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/confirm"
	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/platform/platformtest"
)

func TestParseTrashInfo(t *testing.T) {
	tests := []struct {
		name     string
		in       string
		wantPath string
		wantDate string
		wantErr  string
	}{
		{
			name:     "typical",
			in:       "[Trash Info]\nPath=/home/me/notes%20old.txt\nDeletionDate=2024-01-02T03:04:05\n",
			wantPath: "/home/me/notes old.txt", wantDate: "2024-01-02T03:04:05",
		},
		{
			name:     "spaces, comments and other groups",
			in:       "# x\n[Other]\nDeletionDate=1999-01-01T00:00:00\n[Trash Info]\n DeletionDate = 2025-06-30T23:59:59 \nPath=relative.txt\n",
			wantPath: "relative.txt", wantDate: "2025-06-30T23:59:59",
		},
		{name: "missing date", in: "[Trash Info]\nPath=/x\n", wantErr: "no DeletionDate"},
		{name: "date outside the group", in: "DeletionDate=2024-01-02T03:04:05\n", wantErr: "no DeletionDate"},
		{name: "bad date", in: "[Trash Info]\nDeletionDate=yesterday\n", wantErr: "bad DeletionDate"},
		{name: "date with zone", in: "[Trash Info]\nDeletionDate=2024-01-02T03:04:05Z\n", wantErr: "bad DeletionDate"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseTrashInfo([]byte(tt.in))
			if tt.wantErr != "" {
				assert.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantPath, got.Path)
			assert.Equal(t, tt.wantDate, got.RawDate)
			want, _ := time.ParseInLocation(trashDateLayout, tt.wantDate, time.Local)
			assert.True(t, want.Equal(got.Deleted))
		})
	}
}

// trashFixture is a home directory with a Trash, all under t.TempDir().
type trashFixture struct {
	home string
	fs   *platformtest.RecordingFS
	deps Deps
}

func newTrashFixture(t *testing.T) *trashFixture {
	t.Helper()
	home := t.TempDir()
	f := &trashFixture{home: home, fs: &platformtest.RecordingFS{FS: platform.OSFS{}}}
	f.deps = Deps{
		FS:       f.fs,
		Runner:   &platformtest.FakeRunner{},
		Identity: platform.Identity{Home: home, Username: "me"},
	}
	_, files, info := trashDirs(home)
	require.NoError(t, os.MkdirAll(files, 0o700))
	require.NoError(t, os.MkdirAll(info, 0o700))
	return f
}

// add trashes a file named name, deleted `ago` ago. Use name+"/" for a folder.
func (f *trashFixture) add(t *testing.T, name string, ago time.Duration) (file, info string) {
	t.Helper()
	_, filesDir, infoDir := trashDirs(f.home)
	dir := strings.HasSuffix(name, "/")
	name = strings.TrimSuffix(name, "/")
	file = filepath.Join(filesDir, name)
	if dir {
		write(t, filepath.Join(file, "inner", "a.txt"), 5000)
	} else {
		write(t, file, 5000)
	}
	info = filepath.Join(infoDir, name+trashInfoSuffix)
	f.writeInfo(t, info, name, time.Now().Add(-ago))
	return file, info
}

func (f *trashFixture) writeInfo(t *testing.T, info, name string, when time.Time) {
	t.Helper()
	body := "[Trash Info]\nPath=" + filepath.Join(f.home, "Documents", name) +
		"\nDeletionDate=" + when.Format(trashDateLayout) + "\n"
	require.NoError(t, os.WriteFile(info, []byte(body), 0o600))
}

func onlyTrash() Options { return Options{Only: []string{CatTrash}} }

func TestTrashIsNotADefaultCategory(t *testing.T) {
	f := newFixture(t, false) // the full fixture, every default category
	_, filesDir, infoDir := trashDirs(f.home)
	write(t, filepath.Join(filesDir, "old.txt"), 100)
	write(t, filepath.Join(infoDir, "old.txt.trashinfo"), 0)
	require.NoError(t, os.WriteFile(filepath.Join(infoDir, "old.txt.trashinfo"),
		[]byte("[Trash Info]\nPath=/x\nDeletionDate=2001-01-01T00:00:00\n"), 0o600))

	res, err := Build(context.Background(), f.deps, f.opts())
	require.NoError(t, err)
	for _, a := range res.Plan.Actions {
		assert.False(t, strings.HasPrefix(a.ID, trashIDPrefix), a.ID)
	}
	for _, c := range res.Categories {
		assert.NotEqual(t, CatTrash, c.Name)
	}

	// Even a trash action handed to an executor that was not given
	// --only trash is refused.
	tres, err := Build(context.Background(), f.deps, onlyTrash())
	require.NoError(t, err)
	require.Len(t, tres.Plan.Actions, 1)
	err = Executor(f.deps, f.opts())(context.Background(), tres.Plan.Actions[0])
	assert.ErrorContains(t, err, "trash was not selected")
	assert.FileExists(t, filepath.Join(filesDir, "old.txt"))
}

func TestTrashPlanAndDryRunChangeNothing(t *testing.T) {
	f := newTrashFixture(t)
	oldFile, oldInfo := f.add(t, "old.txt", 40*24*time.Hour)
	oldDir, _ := f.add(t, "old folder/", 90*24*time.Hour)
	newFile, _ := f.add(t, "new.txt", 2*24*time.Hour)
	// Orphans on both sides and an unreadable date: reported, never planned.
	_, filesDir, infoDir := trashDirs(f.home)
	write(t, filepath.Join(filesDir, "no-info.bin"), 10)
	f.writeInfo(t, filepath.Join(infoDir, "gone.txt.trashinfo"), "gone.txt", time.Now().Add(-400*24*time.Hour))
	write(t, filepath.Join(filesDir, "bad-date.txt"), 10)
	require.NoError(t, os.WriteFile(filepath.Join(infoDir, "bad-date.txt.trashinfo"), []byte("[Trash Info]\nDeletionDate=soon\n"), 0o600))

	res, err := Build(context.Background(), f.deps, onlyTrash())
	require.NoError(t, err)
	require.NoError(t, res.Plan.Validate())
	require.Len(t, res.Plan.Actions, 2)
	assert.Equal(t, []string{"clean.trash.old-folder", "clean.trash.old.txt"}, ids(res.Plan))
	for _, a := range res.Plan.Actions {
		assert.Equal(t, confirm.KindDelete, a.Kind)
		assert.Positive(t, a.Bytes)
		assert.False(t, a.OptIn)
	}
	assert.Equal(t, oldDir, res.Plan.Actions[0].Target)
	assert.Equal(t, oldFile, res.Plan.Actions[1].Target)
	assert.Contains(t, res.Plan.Actions[1].Description, "~/Documents/old.txt from the Trash (deleted ")

	joined := strings.Join(res.Warnings, "\n")
	assert.Contains(t, joined, "bad-date.txt.trashinfo: bad DeletionDate")
	assert.Contains(t, joined, "2 entries without a matching item or .trashinfo were left alone")
	assert.Contains(t, joined, "no-info.bin")
	assert.Contains(t, joined, "gone.txt.trashinfo")

	// Build is the --dry-run path: nothing was touched.
	assert.Empty(t, f.fs.Mutations())
	for _, p := range []string{oldFile, oldInfo, newFile, filepath.Join(oldDir, "inner", "a.txt")} {
		assert.FileExists(t, p)
	}

	// A longer age leaves only the 90-day-old folder.
	o := onlyTrash()
	o.TrashOlderThan = 60 * 24 * time.Hour
	res, err = Build(context.Background(), f.deps, o)
	require.NoError(t, err)
	assert.Equal(t, []string{"clean.trash.old-folder"}, ids(res.Plan))
}

func TestTrashExecutorDeletesItemAndInfo(t *testing.T) {
	f := newTrashFixture(t)
	oldFile, oldInfo := f.add(t, "old.txt", 40*24*time.Hour)
	oldDir, dirInfo := f.add(t, "old folder/", 40*24*time.Hour)
	newFile, newInfo := f.add(t, "new.txt", time.Hour)

	res, err := Build(context.Background(), f.deps, onlyTrash())
	require.NoError(t, err)
	run := Executor(f.deps, onlyTrash())
	for _, a := range res.Plan.Actions {
		require.NoError(t, run(context.Background(), a), a.ID)
	}
	for _, p := range []string{oldFile, oldInfo, oldDir, dirInfo} {
		assert.NoFileExists(t, p)
		assert.NoDirExists(t, p)
	}
	assert.FileExists(t, newFile)
	assert.FileExists(t, newInfo)
}

func TestTrashExecutorRechecksDeletionDate(t *testing.T) {
	f := newTrashFixture(t)
	file, info := f.add(t, "old.txt", 40*24*time.Hour)
	res, err := Build(context.Background(), f.deps, onlyTrash())
	require.NoError(t, err)
	require.Len(t, res.Plan.Actions, 1)

	// Restored and trashed again between preview and execution: same name,
	// new DeletionDate.
	f.writeInfo(t, info, "old.txt", time.Now())
	err = Executor(f.deps, onlyTrash())(context.Background(), res.Plan.Actions[0])
	assert.ErrorContains(t, err, "changed since the preview")
	assert.FileExists(t, file)
	assert.FileExists(t, info)
	assert.Empty(t, f.fs.Mutations())
}

func TestTrashExecutorRefusesForgedTargets(t *testing.T) {
	f := newTrashFixture(t)
	file, _ := f.add(t, "old.txt", 40*24*time.Hour)
	res, err := Build(context.Background(), f.deps, onlyTrash())
	require.NoError(t, err)
	good := res.Plan.Actions[0]
	outside := filepath.Join(f.home, "precious.txt")
	write(t, outside, 10)

	run := Executor(f.deps, onlyTrash())
	forged := good
	forged.Target = outside
	assert.Error(t, run(context.Background(), forged))
	forged = good
	forged.ID = "clean.trash.precious.txt"
	assert.Error(t, run(context.Background(), forged))
	assert.FileExists(t, outside)
	assert.FileExists(t, file)
	assert.Empty(t, f.fs.Mutations())
}

func TestTrashThroughSymlinkIsRefused(t *testing.T) {
	f := newTrashFixture(t)
	file, _ := f.add(t, "old.txt", 40*24*time.Hour)
	res, err := Build(context.Background(), f.deps, onlyTrash())
	require.NoError(t, err)
	require.Len(t, res.Plan.Actions, 1)

	// files/ is swapped for a link to somewhere else holding the same name.
	_, filesDir, _ := trashDirs(f.home)
	elsewhere := filepath.Join(t.TempDir(), "files")
	write(t, filepath.Join(elsewhere, "old.txt"), 10)
	require.NoError(t, os.Rename(filesDir, filesDir+".moved"))
	require.NoError(t, os.Symlink(elsewhere, filesDir))

	err = Executor(f.deps, onlyTrash())(context.Background(), res.Plan.Actions[0])
	assert.ErrorContains(t, err, "not a plain directory")
	assert.FileExists(t, filepath.Join(elsewhere, "old.txt"))
	assert.FileExists(t, filepath.Join(filesDir+".moved", filepath.Base(file)))

	res, err = Build(context.Background(), f.deps, onlyTrash())
	require.NoError(t, err)
	assert.Empty(t, res.Plan.Actions)
	assert.Contains(t, strings.Join(res.Warnings, "\n"), "not a plain directory")
}

func TestTrashedSymlinkIsRemovedNotFollowed(t *testing.T) {
	f := newTrashFixture(t)
	target := filepath.Join(t.TempDir(), "real", "data.txt")
	write(t, target, 100)
	_, filesDir, infoDir := trashDirs(f.home)
	link := filepath.Join(filesDir, "link")
	require.NoError(t, os.Symlink(filepath.Dir(target), link))
	f.writeInfo(t, filepath.Join(infoDir, "link.trashinfo"), "link", time.Now().Add(-40*24*time.Hour))

	res, err := Build(context.Background(), f.deps, onlyTrash())
	require.NoError(t, err)
	require.Len(t, res.Plan.Actions, 1)
	require.NoError(t, Executor(f.deps, onlyTrash())(context.Background(), res.Plan.Actions[0]))
	_, err = os.Lstat(link)
	assert.True(t, os.IsNotExist(err), "the link itself is removed")
	assert.FileExists(t, target, "what it pointed to is untouched")
}

func TestTrashIDsForUnusualNames(t *testing.T) {
	f := newTrashFixture(t)
	f.add(t, "Отчёт.txt", 40*24*time.Hour)
	f.add(t, "Résumé.pdf", 40*24*time.Hour)
	f.add(t, "résumé.pdf", 40*24*time.Hour)
	res, err := Build(context.Background(), f.deps, onlyTrash())
	require.NoError(t, err)
	require.NoError(t, res.Plan.Validate())
	require.Len(t, res.Plan.Actions, 3)
	run := Executor(f.deps, onlyTrash())
	for _, a := range res.Plan.Actions {
		assert.True(t, strings.HasPrefix(a.ID, trashIDPrefix), a.ID)
		assert.NotEqual(t, "clean.trash.", a.ID)
		require.NoError(t, run(context.Background(), a), a.ID)
	}
}

func TestThumbnailsJoinCaches(t *testing.T) {
	f := newTrashFixture(t)
	thumbs := filepath.Join(f.home, ".cache", "thumbnails", "large", "x.png")
	write(t, thumbs, 1000)
	res, err := Build(context.Background(), f.deps, Options{Only: []string{CatCaches}})
	require.NoError(t, err)
	a := action(t, res.Plan, "clean.cache.thumbnails")
	assert.Equal(t, filepath.Join(f.home, ".cache", "thumbnails"), a.Target)
	assert.Empty(t, f.fs.Mutations())
	assert.FileExists(t, thumbs)

	require.NoError(t, Executor(f.deps, Options{Only: []string{CatCaches}})(context.Background(), a))
	assert.NoFileExists(t, thumbs)
}

func TestFlatpakIsReportOnly(t *testing.T) {
	runner := &platformtest.FakeRunner{
		Installed: map[string]bool{"flatpak": true},
		Responses: map[string]platformtest.Response{
			"flatpak list --runtime --columns=ref": {Stdout: "org.freedesktop.Platform/x86_64/24.08\norg.freedesktop.Platform.GL.default/x86_64/24.08\n\n"},
		},
	}
	d := Deps{FS: platform.OSFS{}, Runner: runner, Identity: platform.Identity{Home: t.TempDir()}}
	res, err := Build(context.Background(), d, Options{Only: []string{CatFlatpak}})
	require.NoError(t, err)
	assert.Empty(t, res.Plan.Actions, "never an action, never --unused")
	require.Len(t, res.Notes, 1)
	assert.Contains(t, res.Notes[0], "2 runtimes installed")
	assert.Contains(t, res.Notes[0], "flatpak uninstall --unused")
	assert.Equal(t, []string{"flatpak list --runtime --columns=ref"}, runner.Calls())
	assert.Contains(t, res.Categories[0].Detail, "not removed")

	// Without flatpak: skipped quietly.
	d.Runner = &platformtest.FakeRunner{}
	res, err = Build(context.Background(), d, Options{Only: []string{CatFlatpak}})
	require.NoError(t, err)
	assert.Empty(t, res.Warnings)
	assert.Empty(t, res.Notes)
	assert.Equal(t, "flatpak not installed", res.Categories[0].Skipped)
}

func TestParseTrashInfoLongLine(t *testing.T) {
	long := "/home/me/" + strings.Repeat("x", 100<<10)
	got, err := parseTrashInfo([]byte("[Trash Info]\nPath=" + long + "\nDeletionDate=2024-01-02T03:04:05\n"))
	require.NoError(t, err, "a line over 64 KiB must not hide the date")
	assert.Equal(t, long, got.Path)
	assert.Equal(t, "2024-01-02T03:04:05", got.RawDate)
}

// A Path= with terminal escape sequences must not reach the prompt raw.
func TestTrashDescriptionEscapesControlCharacters(t *testing.T) {
	f := newTrashFixture(t)
	_, info := f.add(t, "evil.txt", 40*24*time.Hour)
	require.NoError(t, os.WriteFile(info, []byte("[Trash Info]\nPath=/tmp/a%1B%5B2Kb\nDeletionDate="+
		time.Now().Add(-40*24*time.Hour).Format(trashDateLayout)+"\n"), 0o600))
	res, err := Build(context.Background(), f.deps, onlyTrash())
	require.NoError(t, err)
	require.Len(t, res.Plan.Actions, 1)
	desc := res.Plan.Actions[0].Description
	assert.NotContains(t, desc, "\x1b")
	assert.Contains(t, desc, `/tmp/a\x1b[2Kb`)
	// The executor rebuilds the same escaped description and accepts it.
	require.NoError(t, Executor(f.deps, onlyTrash())(context.Background(), res.Plan.Actions[0]))
}
