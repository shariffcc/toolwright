package cli

import (
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
)

func TestCompletionShells(t *testing.T) {
	for shell, marker := range map[string]string{
		"bash": "__start_tw",
		"zsh":  "#compdef tw",
		"fish": "complete -c tw",
	} {
		t.Run(shell, func(t *testing.T) {
			code, out, _ := run(t, "completion", shell)
			assert.Equal(t, apperr.ExitOK, code)
			assert.Contains(t, out, marker)
		})
	}
}

func TestCompletionBadShellIsUsageError(t *testing.T) {
	code, _, _ := run(t, "completion", "powershell")
	assert.Equal(t, apperr.ExitUsage, code)
	code, _, _ = run(t, "completion")
	assert.Equal(t, apperr.ExitUsage, code)
}

func TestGenerateDocs(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SOURCE_DATE_EPOCH", "1765238400")
	require.NoError(t, GenerateDocs(dir))

	for _, f := range []string{
		"man/tw.1.gz", "man/tw-config.1.gz", "man/tw-config-init.1.gz", "man/tw-version.1.gz",
		"completions/tw.bash", "completions/tw.zsh", "completions/tw.fish",
		"completions/toolwright.bash", "completions/toolwright.zsh", "completions/toolwright.fish",
	} {
		assert.FileExists(t, filepath.Join(dir, f))
	}

	f, err := os.Open(filepath.Join(dir, "man", "tw.1.gz"))
	require.NoError(t, err)
	defer f.Close()
	zr, err := gzip.NewReader(f)
	require.NoError(t, err)
	page, err := io.ReadAll(zr)
	require.NoError(t, err)
	assert.Contains(t, string(page), `.TH "TW" "1"`)

	b, err := os.ReadFile(filepath.Join(dir, "completions", "toolwright.bash"))
	require.NoError(t, err)
	assert.Contains(t, string(b), "__start_toolwright")
}
