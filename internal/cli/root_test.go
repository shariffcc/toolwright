package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/brand"
	"github.com/shariffcc/toolwright/internal/platform"
)

// run executes the CLI in-process with buffers instead of the real terminal.
func run(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper() // makes failures point at the caller's line, not this helper
	var out, errOut bytes.Buffer
	code = Execute(context.Background(), args, strings.NewReader(""), &out, &errOut)
	return code, out.String(), errOut.String()
}

// runFake executes the CLI with a fake runner and filesystem root, for
// commands that call systemctl, apt-get or read /proc.
func runFake(t *testing.T, fs platform.FS, runner platform.Runner, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	a := &app{
		stdin: strings.NewReader(""), stdout: &out, stderr: &errOut,
		tool: "tw", log: slog.New(slog.DiscardHandler),
		fs: fs, runner: runner, getenv: os.Getenv,
	}
	code = execute(context.Background(), a, args)
	return code, out.String(), errOut.String()
}

func TestVersionCommand(t *testing.T) {
	code, out, _ := run(t, "version")
	assert.Equal(t, apperr.ExitOK, code)
	assert.Contains(t, out, "tw dev")
	assert.Contains(t, out, "platform:")
}

func TestUsageErrorsExit2(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{"unknown command", []string{"definitely-not-a-command"}},
		{"unknown flag", []string{"--no-such-flag"}},
		{"extra arg to version", []string{"version", "extra"}},
		{"quiet and verbose", []string{"version", "-q", "-v"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, _, stderr := run(t, tt.args...)
			assert.Equal(t, apperr.ExitUsage, code)
			assert.Contains(t, stderr, "tw: ")
		})
	}
}

func TestRootWithoutArgsShowsHelp(t *testing.T) {
	code, out, _ := run(t)
	assert.Equal(t, apperr.ExitOK, code)
	assert.Contains(t, out, "Usage:")
}

func TestVersionJSONEnvelope(t *testing.T) {
	code, out, stderr := run(t, "version", "--json")
	assert.Equal(t, apperr.ExitOK, code)
	assert.Empty(t, stderr)

	var env struct {
		Tool  string         `json:"tool"`
		OK    bool           `json:"ok"`
		Data  map[string]any `json:"data"`
		Error any            `json:"error"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &env))
	assert.Equal(t, "version", env.Tool)
	assert.True(t, env.OK)
	assert.Nil(t, env.Error)
	assert.Contains(t, env.Data, "go_version")
}

func TestUsageErrorAsJSONEnvelope(t *testing.T) {
	// --json is given but parsing fails on the unknown flag: we must still
	// produce a valid envelope on stdout.
	code, out, _ := run(t, "version", "--json", "--bogus")
	assert.Equal(t, apperr.ExitUsage, code)

	var env struct {
		OK    bool `json:"ok"`
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &env), "stdout: %s", out)
	assert.False(t, env.OK)
	assert.Equal(t, "usage", env.Error.Code)
	assert.Contains(t, env.Error.Message, "bogus")
}

func TestDoctorJSON(t *testing.T) {
	isolate(t)
	code, out, _ := run(t, "doctor", "--json")
	assert.Contains(t, []int{apperr.ExitOK, apperr.ExitCheckFailed}, code)
	var env struct {
		Tool string `json:"tool"`
		Data struct {
			Checks []struct {
				Name   string `json:"name"`
				Status string `json:"status"`
			} `json:"checks"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &env))
	assert.Equal(t, "doctor", env.Tool)
	assert.NotEmpty(t, env.Data.Checks)
}

func TestNoBannerWhenNotATerminal(t *testing.T) {
	for _, args := range [][]string{{}, {"version"}} {
		_, out, _ := run(t, args...)
		assert.NotContains(t, out, "██", "banner must not appear in pipes: %v", args)
		assert.NotContains(t, out, "##", "nor its ASCII fallback: %v", args)
	}
}

func TestWriteBannerModes(t *testing.T) {
	var colored, plain bytes.Buffer
	writeBanner(&colored, brand.BannerOptions{Color: true, Unicode: true, Subtitle: "v1.0.0"})
	writeBanner(&plain, brand.BannerOptions{Subtitle: "v1.0.0"})
	assert.Contains(t, colored.String(), "\x1b[38;5;")
	assert.NotContains(t, plain.String(), "\x1b[")
	assert.Contains(t, plain.String(), "##", "ASCII fallback")
}
