package testutil

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/platform"
)

// BootedFS is a fake root where systemd looks booted (/run/systemd/system
// exists), for tests that drive systemd.Client with a FakeRunner.
func BootedFS(t *testing.T) platform.OSFS {
	t.Helper()
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "run", "systemd", "system"), 0o750))
	return platform.OSFS{Root: root}
}
