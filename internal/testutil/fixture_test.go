package testutil

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStripHeader(t *testing.T) {
	// The output's own "# " lines (a crontab's comments) are kept.
	got, err := StripHeader([]byte("# image: x\n# command: crontab -l\n# exit: 0\n# m h dom mon dow command\n*/5 * * * * echo hi\n"))
	require.NoError(t, err)
	assert.Equal(t, "# m h dom mon dow command\n*/5 * * * * echo hi\n", string(got))

	for _, bad := range []string{"plain", "# image: x\n# exit: 0\ndata\n", "# image: x\n# command: y\n# exit: 0"} {
		_, err := StripHeader([]byte(bad))
		assert.Error(t, err, bad)
	}
}

// Every fixture has the 3-line header, so no output line is ever eaten.
func TestEveryFixtureHasHeader(t *testing.T) {
	root := filepath.Join(repoRoot(t), "testdata", "fixtures")
	n := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() == "README.md" {
			return err
		}
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		_, err = StripHeader(data)
		assert.NoError(t, err, path)
		n++
		return nil
	})
	require.NoError(t, err)
	assert.Positive(t, n)
}

func TestFixtureReadsWithoutHeader(t *testing.T) {
	got := Fixture(t, "cron/debian-12/crontab-l-none.txt")
	assert.Equal(t, "no crontab for root\n", string(got))
}
