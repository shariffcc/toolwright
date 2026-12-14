package config

import (
	"testing"
	"time"

	"github.com/pelletier/go-toml/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/platform"
)

func TestTemplateMatchesDefault(t *testing.T) {
	var fromTemplate Config
	require.NoError(t, toml.Unmarshal([]byte(Template), &fromTemplate))
	assert.Equal(t, Default(), fromTemplate)
	require.NoError(t, Default().Validate())
}

func TestLoadMissingDefaultFileUsesDefaults(t *testing.T) {
	fsys := platform.OSFS{Root: t.TempDir()}
	cfg, src, err := Load(fsys, "/home/u/.config/toolwright/config.toml", false)
	require.NoError(t, err)
	assert.False(t, src.Exists)
	assert.Equal(t, Default(), cfg)
}

func TestLoadMissingExplicitFileIsUsageError(t *testing.T) {
	fsys := platform.OSFS{Root: t.TempDir()}
	_, _, err := Load(fsys, "/nope.toml", true)
	assert.Equal(t, apperr.CodeUsage, apperr.CodeOf(err))
}

func TestLoadPartialFileKeepsDefaults(t *testing.T) {
	fsys := platform.OSFS{Root: t.TempDir()}
	require.NoError(t, fsys.WriteFile("/c.toml", []byte(`
[ssl]
warn_days = 30

[monitor]          # unknown (future) sections are ignored
interval = "1m"
`), 0o600))

	cfg, src, err := Load(fsys, "/c.toml", true)
	require.NoError(t, err)
	assert.True(t, src.Exists)
	assert.Equal(t, 30, cfg.SSL.WarnDays)
	assert.Equal(t, "auto", cfg.General.Color, "untouched keys keep defaults")
	assert.Equal(t, 30*24*time.Hour, cfg.NodeModulesAge())
}

func TestLoadRejectsInvalidValues(t *testing.T) {
	cases := map[string]string{
		"bad color":    "[general]\ncolor = \"rainbow\"",
		"bad duration": "[clean]\njournal_keep = \"soon\"",
		"bad toml":     "[general\n",
		"negative":     "[ssl]\nwarn_days = -1",
		// v1.2 sections
		"bad trash age":      "[clean]\ntrash_older_than = \"later\"",
		"zero trash age":     "[clean]\ntrash_older_than = \"0d\"",
		"bad public ip url":  "[net]\npublic_ip_url = \"ftp://x\"",
		"bad latency target": "[net]\nlatency_targets = [\"1.1.1.1\"]",
		"bad resolver":       "[dns]\nresolvers = [\"dns.google\"]",
		"zero share expire":  "[share]\nexpire = \"0s\"",
		"empty receive dir":  "[share]\nreceive_dir = \"\"",
		"bad share size":     "[share]\nmax_size = \"huge\"",
		"bad dupes size":     "[dupes]\nmin_size = \"tiny\"",
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			fsys := platform.OSFS{Root: t.TempDir()}
			require.NoError(t, fsys.WriteFile("/c.toml", []byte(body), 0o600))
			_, _, err := Load(fsys, "/c.toml", true)
			assert.Error(t, err)
		})
	}
}

func TestWriteTemplateAndExists(t *testing.T) {
	fsys := platform.OSFS{Root: t.TempDir()}
	path := "/home/u/.config/toolwright/config.toml"

	ok, err := Exists(fsys, path)
	require.NoError(t, err)
	assert.False(t, ok)

	require.NoError(t, WriteTemplate(fsys, path))
	ok, err = Exists(fsys, path)
	require.NoError(t, err)
	assert.True(t, ok)

	cfg, _, err := Load(fsys, path, true)
	require.NoError(t, err)
	assert.Equal(t, Default(), cfg)
}

func TestDefaultPathUnderSudo(t *testing.T) {
	id := platform.Identity{IsRoot: true, SudoUser: "alice", Home: "/home/alice"}
	env := func(string) string { return "/root/.config" }
	assert.Equal(t, "/home/alice/.config/toolwright/config.toml", DefaultPath(id, env))
}

func TestEditorCommand(t *testing.T) {
	none := func(string) (string, error) { return "", assert.AnError }
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

	got, err := EditorCommand(env(map[string]string{"VISUAL": "code --wait", "EDITOR": "vim"}), none)
	require.NoError(t, err)
	assert.Equal(t, []string{"code", "--wait"}, got, "VISUAL wins")

	got, err = EditorCommand(env(map[string]string{"EDITOR": "vim"}), none)
	require.NoError(t, err)
	assert.Equal(t, []string{"vim"}, got)

	onlyNano := func(n string) (string, error) {
		if n == "nano" {
			return "/bin/nano", nil
		}
		return "", assert.AnError
	}
	got, err = EditorCommand(env(nil), onlyNano)
	require.NoError(t, err)
	assert.Equal(t, []string{"/bin/nano"}, got)

	_, err = EditorCommand(env(nil), none)
	assert.Error(t, err)
}

func TestMCPMaxOutput(t *testing.T) {
	cfg := Default()
	assert.Equal(t, 32<<10, cfg.MCPMaxOutput())
	for _, bad := range []string{"lots", "512", "128M"} {
		cfg.MCP.MaxOutput = bad
		assert.Error(t, cfg.Validate(), bad)
	}
	cfg.MCP.MaxOutput = "1M"
	require.NoError(t, cfg.Validate())
	assert.Equal(t, 1<<20, cfg.MCPMaxOutput())
}
