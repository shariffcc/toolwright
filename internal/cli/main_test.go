package cli

import (
	"context"
	"encoding/json"
	"os"
	"testing"
)

// execArgsEnv carries the arguments when the test binary runs as tw.
const execArgsEnv = "TW_TEST_EXEC_ARGS"

// TestMain runs once before all tests in this package. It points HOME at an
// empty temp dir so no test can read the developer's real config, even tests
// that forget to call isolate().
func TestMain(m *testing.M) {
	// Re-exec hook: a test can start this test binary as if it were `tw`
	// (see runAsTW), to check what a real process writes to stdout.
	if raw := os.Getenv(execArgsEnv); raw != "" {
		var args []string
		if err := json.Unmarshal([]byte(raw), &args); err != nil {
			panic(err)
		}
		os.Exit(Execute(context.Background(), args, os.Stdin, os.Stdout, os.Stderr))
	}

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
