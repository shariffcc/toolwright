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
