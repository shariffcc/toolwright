package apperr

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestExitCode(t *testing.T) {
	// Table-driven tests: one slice of cases, one loop. This is the most
	// common testing style in Go.
	tests := []struct {
		name string
		err  error
		want int
	}{
		{"nil", nil, ExitOK},
		{"plain error", errors.New("boom"), ExitError},
		{"not found", New(CodeNotFound, "nothing on port 1"), ExitError},
		{"usage", Usage("bad flag"), ExitUsage},
		{"check failed", New(CodeCheckFailed, "cert expiring"), ExitCheckFailed},
		{"permission", New(CodePermissionDenied, "nope"), ExitPermissionDenied},
		{"aborted", New(CodeAborted, "user said no"), ExitAborted},
		{"confirmation required", New(CodeConfirmationRequired, "need --yes"), ExitAborted},
		{"network unavailable", New(CodeNetworkUnavailable, "no route"), ExitError},
		{"wrapped app error", fmt.Errorf("outer: %w", Usage("inner")), ExitUsage},
		{"raw os permission", fmt.Errorf("open: %w", fs.ErrPermission), ExitPermissionDenied},
		{"context canceled", fmt.Errorf("scan: %w", context.Canceled), ExitAborted},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, ExitCode(tt.err))
		})
	}
}

func TestErrorMessage(t *testing.T) {
	cause := errors.New("connection refused")
	err := Wrap(CodeInternal, cause, "dial %s", "example.com:443")

	assert.Equal(t, "dial example.com:443: connection refused", err.Error())
	assert.ErrorIs(t, err, cause, "Unwrap must expose the cause")
	assert.Equal(t, "usage", New(CodeUsage, "").Error(), "falls back to the code")
}
