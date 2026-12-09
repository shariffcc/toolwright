package cli

import (
	"os"
	"testing"
)

// TestMain runs once before all tests in this package. It points HOME at an
// empty temp dir so no test can read the developer's real config, even tests
// that forget to call isolate().
func TestMain(m *testing.M) {
	home, err := os.MkdirTemp("", "tw-cli-test-")
	if err != nil {
		panic(err)
	}
	_ = os.Setenv("HOME", home)
	_ = os.Setenv("XDG_CONFIG_HOME", home+"/.config")
	_ = os.Setenv("XDG_STATE_HOME", home+"/.local/state")
	_ = os.Unsetenv("SUDO_USER")
	code := m.Run()
	_ = os.RemoveAll(home)
	os.Exit(code)
}
