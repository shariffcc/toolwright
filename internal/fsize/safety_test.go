package fsize

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMountsUnder(t *testing.T) {
	fixture := filepath.Join(t.TempDir(), "mountinfo")
	require.NoError(t, os.WriteFile(fixture, []byte(
		"22 1 8:2 / / rw,relatime - ext4 /dev/sda2 rw\n"+
			"40 22 8:17 / /home/u/mnt/usb rw - vfat /dev/sdb1 rw\n"+
			"41 22 0:50 / /home/u/My\\040Share rw - cifs //nas/share rw\n"+
			"42 22 0:51 / /home/u/projects-other rw - ext4 /dev/sdc1 rw\n"), 0o600))
	old := mountInfoPath
	mountInfoPath = fixture
	t.Cleanup(func() { mountInfoPath = old })

	got, err := MountsUnder("/home/u/mnt")
	require.NoError(t, err)
	assert.Equal(t, []string{"/home/u/mnt/usb"}, got)

	got, err = MountsUnder("/home/u/My Share")
	require.NoError(t, err)
	assert.Equal(t, []string{"/home/u/My Share"}, got, "octal escapes are decoded; the dir itself counts")

	got, err = MountsUnder("/home/u/projects")
	require.NoError(t, err)
	assert.Empty(t, got, "a sibling with a common prefix is not inside")

	assert.Error(t, SafeToRemove("/home/u/mnt"), "refuses a dir with a mount inside")
}

func TestCheckAncestors(t *testing.T) {
	base := t.TempDir()
	owner, err := OwnerOf(base)
	require.NoError(t, err)

	ok := filepath.Join(base, "a", "b", "node_modules")
	require.NoError(t, os.MkdirAll(ok, 0o755))
	assert.NoError(t, CheckAncestors(ok, owner))

	// A world-writable parent without the sticky bit lets anyone swap the
	// path, so it is refused.
	open := filepath.Join(base, "open")
	require.NoError(t, os.MkdirAll(filepath.Join(open, "x"), 0o755))
	require.NoError(t, os.Chmod(open, 0o777)) //nolint:gosec // the point of the test
	err = CheckAncestors(filepath.Join(open, "x"), owner)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "world-writable")

	// With the sticky bit (like /tmp) it is fine.
	require.NoError(t, os.Chmod(open, 0o777|os.ModeSticky)) //nolint:gosec // the point of the test
	assert.NoError(t, CheckAncestors(filepath.Join(open, "x"), owner))

	// A parent owned by someone not trusted is refused (unless we run as
	// that someone, i.e. the owner list includes them).
	if owner != 0 {
		err = CheckAncestors(ok, owner+12345)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "owned by another user")
	}
}

// As root, an unsafe ancestor blocks the delete; as a normal user (e.g. on an
// NTFS drive where everything is 0777) only the mount check applies.
func TestSafeToRemoveAncestorCheckOnlyAsRoot(t *testing.T) {
	base := t.TempDir()
	open := filepath.Join(base, "open")
	target := filepath.Join(open, "node_modules")
	require.NoError(t, os.MkdirAll(target, 0o755))
	require.NoError(t, os.Chmod(open, 0o777)) //nolint:gosec // the point of the test
	owner, err := OwnerOf(base)
	require.NoError(t, err)

	old := euid
	t.Cleanup(func() { euid = old })

	euid = func() int { return 1000 }
	assert.NoError(t, SafeToRemove(target, owner))

	euid = func() int { return 0 }
	err = SafeToRemove(target, owner)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "world-writable")
}
