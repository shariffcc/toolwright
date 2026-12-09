package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/shariffcc/toolwright/internal/apperr"
)

// run executes the CLI in-process with buffers instead of the real terminal.
func run(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper() // makes failures point at the caller's line, not this helper
	var out, errOut bytes.Buffer
	code = Execute(context.Background(), args, strings.NewReader(""), &out, &errOut)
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
