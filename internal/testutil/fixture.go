package testutil

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// Fixture returns a file from the repository's testdata/fixtures folder (real
// command output captured in containers, see testdata/fixtures/README.md),
// without its 3-line header.
//
//	out := testutil.Fixture(t, "systemd/debian-12/list-units-json.json")
func Fixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repoRoot(t), "testdata", "fixtures", name))
	require.NoError(t, err)
	body, err := StripHeader(data)
	require.NoError(t, err, name)
	return body
}

// FixtureImages are the releases every fixture topic was captured on.
var FixtureImages = []string{"debian-12", "ubuntu-22.04", "ubuntu-24.04"}

// headerLines start the three lines every fixture begins with.
var headerLines = []string{"# image: ", "# command: ", "# exit: "}

// StripHeader drops exactly the fixture header: one "# image:", one
// "# command:" and one "# exit:" line, in that order. Anything after them
// is the command's output, even lines starting with "# " (a crontab's own
// comments), so it is kept.
func StripHeader(data []byte) ([]byte, error) {
	for _, prefix := range headerLines {
		if !bytes.HasPrefix(data, []byte(prefix)) {
			return nil, fmt.Errorf("fixture header: want a line starting with %q", prefix)
		}
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			return nil, fmt.Errorf("fixture header: line %q has no newline", prefix)
		}
		data = data[i+1:]
	}
	return data, nil
}

// repoRoot walks up from the test's working directory (its package folder)
// to the folder holding go.mod.
func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	require.NoError(t, err)
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		require.NotEqual(t, dir, parent, "go.mod not found above the test directory")
		dir = parent
	}
}
