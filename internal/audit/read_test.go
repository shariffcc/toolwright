package audit

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
)

func TestReadBothFilesOldestFirst(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	base := time.Date(2026, 12, 13, 8, 0, 0, 0, time.UTC)
	line := func(min int, tool, caller string) string {
		return fmt.Sprintf(`{"time":%q,"caller":%q,"tool":%q,"action":"a","kind":"k","target":"t","result":"done"}`+"\n",
			base.Add(time.Duration(min)*time.Minute).Format(time.RFC3339), caller, tool)
	}
	// The rotated file holds the older entries; a v1.0 entry has no args.
	require.NoError(t, os.WriteFile(path+".1", []byte(line(0, "clean", "cli")+line(1, "ports", "cli")), 0o600))
	require.NoError(t, os.WriteFile(path, []byte(line(2, "sys", "mcp")+"{not json\n\n"+line(3, "clean", "cli")+`{"tool":"x"}`+"\n"), 0o600))

	log, err := Read(path, Query{})
	require.NoError(t, err)
	assert.Equal(t, 4, log.Matched)
	assert.Equal(t, 2, log.Damaged, "bad JSON and an entry without time; blank lines are ignored")
	var tools []string
	for _, e := range log.Entries {
		tools = append(tools, e.Tool)
	}
	assert.Equal(t, []string{"clean", "ports", "sys", "clean"}, tools)

	log, err = Read(path, Query{Tool: "clean"})
	require.NoError(t, err)
	assert.Len(t, log.Entries, 2)

	log, err = Read(path, Query{Caller: "mcp"})
	require.NoError(t, err)
	require.Len(t, log.Entries, 1)
	assert.Equal(t, "sys", log.Entries[0].Tool)

	log, err = Read(path, Query{Since: base.Add(2 * time.Minute)})
	require.NoError(t, err)
	assert.Len(t, log.Entries, 2, "since is inclusive")

	log, err = Read(path, Query{Limit: 3})
	require.NoError(t, err)
	assert.Equal(t, 4, log.Matched)
	require.Len(t, log.Entries, 3, "the most recent 3")
	assert.Equal(t, "ports", log.Entries[0].Tool)
}

func TestReadMissingLogIsEmptyAndCreatesNothing(t *testing.T) {
	dir := t.TempDir()
	log, err := Read(filepath.Join(dir, "audit.jsonl"), Query{})
	require.NoError(t, err)
	assert.Empty(t, log.Entries)
	assert.NotNil(t, log.Entries, "[] not null in JSON")
	files, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Empty(t, files, "a reader never creates the log or its lock")
}

// A writer rotating as fast as it can never makes a reader skip, repeat or
// reorder entries: Read holds the shared lock across both files.
func TestReadDuringRotationIsConsistent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	w := NewWriter(path, nil)
	w.max = 600 // rotate every few entries

	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-done:
				return
			default:
			}
			assert.NoError(t, w.Write(Entry{Caller: "cli", Tool: "t", Target: strconv.Itoa(i), Result: "done"}))
		}
	}()
	for range 200 {
		log, err := Read(path, Query{})
		require.NoError(t, err)
		prev := -1
		for _, e := range log.Entries {
			n, err := strconv.Atoi(e.Target)
			require.NoError(t, err)
			// .1 then the live file are one unbroken run of entries:
			// a rotation between the two reads would leave a gap.
			if prev >= 0 {
				require.Equal(t, prev+1, n, "gap, duplicate or out of order")
			}
			prev = n
		}
	}
	close(done)
	wg.Wait()
}

// A log or lock written by tw under sudo is root's and 0600: the user gets
// permission_denied with the fix, not a bare error.
func TestRootOwnedLogIsPermissionDenied(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read any file")
	}
	for _, unreadable := range []string{"audit.jsonl", "audit.jsonl.lock"} {
		dir := t.TempDir()
		path := filepath.Join(dir, "audit.jsonl")
		require.NoError(t, os.WriteFile(path, nil, 0o600))
		require.NoError(t, os.WriteFile(path+".lock", nil, 0o600))
		require.NoError(t, os.Chmod(filepath.Join(dir, unreadable), 0))

		_, err := Read(path, Query{})
		assert.Equal(t, apperr.CodePermissionDenied, apperr.CodeOf(err), unreadable)
		assert.ErrorContains(t, err, "run with sudo", unreadable)
	}
}
