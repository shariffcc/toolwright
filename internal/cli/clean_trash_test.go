package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/confirm"
	"github.com/shariffcc/toolwright/internal/output"
	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/platform/platformtest"
	"github.com/shariffcc/toolwright/internal/testutil"
)

// cleanTrashSamplePlan is what `tw clean --only trash` shows, with fixed
// paths and sizes.
func cleanTrashSamplePlan() confirm.Plan {
	return confirm.Plan{Tool: "clean", Summary: "clean up trash", Actions: []confirm.Action{
		{
			ID: "clean.trash.holiday-2023", Kind: confirm.KindDelete,
			Target:      "/home/you/.local/share/Trash/files/holiday 2023",
			Description: "Delete ~/Pictures/holiday 2023 from the Trash (deleted 2026-10-02 18:12:40)",
			Bytes:       812 << 20,
		},
		{
			ID: "clean.trash.old-notes.txt", Kind: confirm.KindDelete,
			Target:      "/home/you/.local/share/Trash/files/old-notes.txt",
			Description: "Delete ~/Documents/old-notes.txt from the Trash (deleted 2026-11-01 09:30:00)",
			Bytes:       4096,
		},
	}}
}

func TestRenderCleanTrashGolden(t *testing.T) {
	r, buf := plainRenderer()
	renderPlan(r, cleanTrashSamplePlan())
	testutil.Golden(t, "clean_trash_plain", buf.Bytes())

	var js bytes.Buffer
	env := output.NewEnvelope("clean", "dev", confirm.NewOutcome(cleanTrashSamplePlan(), true, nil), nil, nil)
	require.NoError(t, output.WriteJSON(&js, env))
	testutil.Golden(t, "clean_trash_json", js.Bytes())
}

// cleanTrashItem puts name in the temp HOME's Trash, deleted ago ago.
func cleanTrashItem(t *testing.T, home, name string, ago time.Duration) (file, info string) {
	t.Helper()
	trash := filepath.Join(home, ".local", "share", "Trash")
	file = filepath.Join(trash, "files", name)
	info = filepath.Join(trash, "info", name+".trashinfo")
	mkfile(t, file, 8<<10)
	mkfile(t, info, 0)
	body := "[Trash Info]\nPath=" + filepath.Join(home, name) + "\nDeletionDate=" +
		time.Now().Add(-ago).Format("2006-01-02T15:04:05") + "\n"
	require.NoError(t, os.WriteFile(info, []byte(body), 0o600))
	return file, info
}

// TestCleanTrashOnlyWhenNamed proves the Trash is never emptied by a plain
// `tw clean --yes`, that --dry-run changes nothing, and that --only trash
// --yes removes only items older than the limit. The runner is a fake with
// nothing installed, so no system command can run against this machine.
func TestCleanTrashOnlyWhenNamed(t *testing.T) {
	isolate(t)
	noDocker(t)
	home := os.Getenv("HOME")
	oldFile, oldInfo := cleanTrashItem(t, home, "old.txt", 45*24*time.Hour)
	newFile, newInfo := cleanTrashItem(t, home, "new.txt", 24*time.Hour)
	runner := &platformtest.FakeRunner{}

	// No --only: every default category, never trash.
	code, out, _ := runFake(t, platform.OSFS{}, runner, "clean", "--yes", "--json")
	require.Equal(t, apperr.ExitOK, code, out)
	assert.NotContains(t, out, "clean.trash")
	assert.FileExists(t, oldFile)
	assert.FileExists(t, oldInfo)

	code, out, _ = runFake(t, platform.OSFS{}, runner, "clean", "--only", "trash", "--dry-run", "--json")
	require.Equal(t, apperr.ExitOK, code, out)
	var o struct {
		Data confirm.Outcome `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &o))
	require.Len(t, o.Data.Plan.Actions, 1)
	assert.Equal(t, "clean.trash.old.txt", o.Data.Plan.Actions[0].ID)
	assert.Equal(t, oldFile, o.Data.Plan.Actions[0].Target)
	assert.FileExists(t, oldFile, "dry run deletes nothing")
	assert.FileExists(t, oldInfo)

	// --older-than also sets the trash age.
	code, out, _ = runFake(t, platform.OSFS{}, runner, "clean", "--only", "trash", "--older-than", "60d", "--dry-run", "--json")
	require.Equal(t, apperr.ExitOK, code, out)
	assert.NotContains(t, out, "clean.trash.old.txt")

	code, out, _ = runFake(t, platform.OSFS{}, runner, "clean", "--only", "trash", "--yes", "--json")
	require.Equal(t, apperr.ExitOK, code, out)
	assert.NoFileExists(t, oldFile)
	assert.NoFileExists(t, oldInfo)
	assert.FileExists(t, newFile, "too recent: kept")
	assert.FileExists(t, newInfo)
	assert.Empty(t, runner.Calls(), "nothing was run")
}

// TestCleanCachesIncludeThumbnails: v1.2 adds ~/.cache/thumbnails to caches.
func TestCleanCachesIncludeThumbnails(t *testing.T) {
	isolate(t)
	noDocker(t)
	home := os.Getenv("HOME")
	thumb := filepath.Join(home, ".cache", "thumbnails", "normal", "a.png")
	mkfile(t, thumb, 16<<10)

	code, out, _ := runFake(t, platform.OSFS{}, &platformtest.FakeRunner{}, "clean", "--only", "caches", "--dry-run", "--json")
	require.Equal(t, apperr.ExitOK, code, out)
	assert.Contains(t, out, "clean.cache.thumbnails")
	assert.FileExists(t, thumb)
}
