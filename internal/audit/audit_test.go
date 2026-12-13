package audit

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWriterAppendsJSONLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "toolwright", "audit.jsonl")
	w := NewWriter(path, nil)
	w.now = func() time.Time { return time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC) }

	require.NoError(t, w.Write(Entry{Caller: "cli", Tool: "clean", Action: "clean.apt-cache", Result: "done"}))
	require.NoError(t, w.Write(Entry{Caller: "cli", Tool: "ports", Action: "ports.kill.pid-42", Result: "failed", Error: "EPERM"}))

	f, err := os.Open(path)
	require.NoError(t, err)
	defer f.Close()

	var entries []Entry
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var e Entry
		require.NoError(t, json.Unmarshal(sc.Bytes(), &e))
		entries = append(entries, e)
	}
	require.Len(t, entries, 2)
	assert.Equal(t, "clean.apt-cache", entries[0].Action)
	assert.Equal(t, "2026-12-09T10:00:00Z", entries[0].Time.Format(time.RFC3339))
	assert.Equal(t, "EPERM", entries[1].Error)

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm(), "audit log must be private")
}

func TestWriterIsSafeForConcurrentUse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	w := NewWriter(path, nil)

	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			assert.NoError(t, w.Write(Entry{Tool: "t", Action: string(rune('a' + i))}))
		}()
	}
	wg.Wait()

	b, err := os.ReadFile(path)
	require.NoError(t, err)
	lines := 0
	for _, c := range b {
		if c == '\n' {
			lines++
		}
	}
	assert.Equal(t, 20, lines)
}

func countLines(t *testing.T, path string) int {
	t.Helper()
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return 0
	}
	require.NoError(t, err)
	n := 0
	for _, c := range b {
		if c == '\n' {
			n++
		}
	}
	return n
}

func TestWriterRedactsArgsTargetAndError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	key := "AKIA" + "ABCDEFGHIJKLMNOP"
	args := map[string]any{"url": "https://u:p@example.com/x?token=1", "list": []any{key}, "port": 3000.0}
	require.NoError(t, NewWriter(path, nil).Write(Entry{Caller: "mcp", Tool: "http", Result: "error",
		Target: "https://u:p@example.com/y", ErrorCode: "check_failed", Args: args,
		Error: "invalid domain https://admin:hunter2@example.com/?key=" + key}))

	b, err := os.ReadFile(path)
	require.NoError(t, err)
	var e Entry
	require.NoError(t, json.Unmarshal(b, &e))
	assert.Equal(t, "https://example.com/x", e.Args["url"])
	assert.Equal(t, []any{"[redacted]"}, e.Args["list"])
	assert.Equal(t, 3000.0, e.Args["port"])
	assert.Equal(t, "check_failed", e.ErrorCode)
	assert.Equal(t, "https://example.com/y", e.Target)
	assert.Equal(t, "invalid domain https://example.com/", e.Error)
	assert.NotContains(t, string(b), key)
	assert.NotContains(t, string(b), "hunter2")
	assert.Equal(t, key, args["list"].([]any)[0], "the caller's map is not modified")
}

func TestWriterRotatesAtMaxSize(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	w := NewWriter(path, nil)
	w.now = func() time.Time { return time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC) } // same-size lines
	entry := Entry{Caller: "cli", Tool: "clean", Action: "clean.apt-cache", Result: "done"}
	require.NoError(t, w.Write(entry))
	info, err := os.Stat(path)
	require.NoError(t, err)
	w.max = 3 * info.Size() // full after three entries

	for range 2 {
		require.NoError(t, w.Write(entry))
	}
	require.NoError(t, w.Write(Entry{Caller: "cli", Tool: "clean", Action: "rotated", Result: "done"}))

	assert.Equal(t, 3, countLines(t, path+".1"), "full log renamed, entries kept")
	assert.Equal(t, 1, countLines(t, path))
	for _, p := range []string{path, path + ".1", path + ".lock"} {
		info, err := os.Stat(p)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm(), p)
	}
}

// TestRotationRaceLosesNothing runs two independent writers (as two tw
// processes would be) across the rotation threshold. Exactly one rotation
// may happen; without the lock both could rename and the second rename
// would replace the full backup, losing its entries.
func TestRotationRaceLosesNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	const prefill, perWriter = 100, 50

	seed := NewWriter(path, nil)
	for range prefill {
		require.NoError(t, seed.Write(Entry{Caller: "cli", Tool: "seed", Result: "done"}))
	}
	info, err := os.Stat(path)
	require.NoError(t, err)

	var wg sync.WaitGroup
	for range 2 {
		w := NewWriter(path, nil)
		w.max = info.Size() // full now: the first write rotates
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range perWriter {
				assert.NoError(t, w.Write(Entry{Caller: "mcp", Tool: "sys", Result: "ok"}))
			}
		}()
	}
	wg.Wait()

	assert.Equal(t, prefill, countLines(t, path+".1"), "the backup holds every seeded entry")
	assert.Equal(t, 2*perWriter, countLines(t, path))
}
