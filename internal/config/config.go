// Package config loads and validates ~/.config/toolwright/config.toml.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/units"
)

// Config is the typed form of config.toml. Unknown sections (e.g. [monitor]
// from later versions) are ignored, so a newer config file still works with
// an older tw.
type Config struct {
	General General `toml:"general" json:"general"`
	Clean   Clean   `toml:"clean" json:"clean"`
	SSL     SSL     `toml:"ssl" json:"ssl"`
	MCP     MCP     `toml:"mcp" json:"mcp"` // v1.1
}

// General holds settings shared by many commands.
type General struct {
	ProjectRoots []string `toml:"project_roots" json:"project_roots"`
	Color        string   `toml:"color" json:"color"` // auto | always | never
}

// Clean configures `tw clean`.
type Clean struct {
	NodeModulesOlderThan string `toml:"node_modules_older_than" json:"node_modules_older_than"`
	JournalKeep          string `toml:"journal_keep" json:"journal_keep"`
}

// SSL configures `tw ssl`.
type SSL struct {
	Domains  []string `toml:"domains" json:"domains"`
	WarnDays int      `toml:"warn_days" json:"warn_days"`
}

// MCP configures `tw mcp`.
type MCP struct {
	// MaxOutput caps one tool result ("32K"); larger results are cut.
	MaxOutput string `toml:"max_output" json:"max_output"`
}

// Default returns the built-in configuration used when no file exists.
func Default() Config {
	return Config{
		General: General{
			ProjectRoots: []string{"~/projects", "~/code", "~/src"},
			Color:        "auto",
		},
		Clean: Clean{
			NodeModulesOlderThan: "30d",
			JournalKeep:          "7d",
		},
		SSL: SSL{
			Domains:  []string{},
			WarnDays: 14,
		},
		MCP: MCP{
			MaxOutput: "32K",
		},
	}
}

// MCPMaxOutput returns mcp.max_output in bytes. Validate has already
// checked it parses and fits in an int.
func (c Config) MCPMaxOutput() int {
	n, _ := units.ParseSize(c.MCP.MaxOutput)
	return int(n)
}

// NodeModulesAge returns clean.node_modules_older_than as a duration.
// Validate has already checked it parses, so the error is ignored here.
func (c Config) NodeModulesAge() time.Duration {
	d, _ := units.ParseDuration(c.Clean.NodeModulesOlderThan)
	return d
}

// JournalKeepDuration returns clean.journal_keep as a duration.
func (c Config) JournalKeepDuration() time.Duration {
	d, _ := units.ParseDuration(c.Clean.JournalKeep)
	return d
}

// Validate reports the first invalid setting.
func (c Config) Validate() error {
	if !slices.Contains([]string{"auto", "always", "never"}, c.General.Color) {
		return fmt.Errorf("general.color must be auto, always or never (got %q)", c.General.Color)
	}
	if _, err := units.ParseDuration(c.Clean.NodeModulesOlderThan); err != nil {
		return fmt.Errorf("clean.node_modules_older_than: %w", err)
	}
	if _, err := units.ParseDuration(c.Clean.JournalKeep); err != nil {
		return fmt.Errorf("clean.journal_keep: %w", err)
	}
	if c.SSL.WarnDays < 0 {
		return fmt.Errorf("ssl.warn_days must be >= 0 (got %d)", c.SSL.WarnDays)
	}
	if n, err := units.ParseSize(c.MCP.MaxOutput); err != nil {
		return fmt.Errorf("mcp.max_output: %w", err)
	} else if n < 1<<10 || n > 64<<20 {
		return fmt.Errorf("mcp.max_output must be between 1K and 64M (got %q)", c.MCP.MaxOutput)
	}
	return nil
}

// DefaultPath is <config dir>/toolwright/config.toml for the given identity.
func DefaultPath(id platform.Identity, getenv func(string) string) string {
	return filepath.Join(id.ConfigDir(getenv), "toolwright", "config.toml")
}

// Source describes where the configuration came from.
type Source struct {
	Path   string `json:"path"`
	Exists bool   `json:"exists"` // false: built-in defaults were used
}

// Load reads the config file at path. A missing file is fine when the path is
// the default one (defaults are used); it is an error when the user asked for
// it explicitly with --config.
func Load(fsys platform.FS, path string, explicit bool) (Config, Source, error) {
	cfg := Default()
	src := Source{Path: path}

	data, err := fsys.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist) && !explicit:
		return cfg, src, nil
	case errors.Is(err, fs.ErrNotExist):
		return cfg, src, apperr.Usage("config file %s does not exist", path)
	case err != nil:
		// %w wraps err, so callers can still detect e.g. permission errors
		// with errors.Is(err, fs.ErrPermission).
		return cfg, src, fmt.Errorf("reading config: %w", err)
	}
	src.Exists = true

	// Unmarshal into the defaults: keys missing from the file keep their
	// default value instead of becoming zero values.
	if err := toml.Unmarshal(data, &cfg); err != nil {
		return cfg, src, fmt.Errorf("parsing %s: %w", path, err)
	}
	if err := cfg.Validate(); err != nil {
		return cfg, src, fmt.Errorf("invalid config %s: %w", path, err)
	}
	return cfg, src, nil
}

// Marshal renders cfg as TOML (used by `tw config show`).
func Marshal(cfg Config) ([]byte, error) {
	return toml.Marshal(cfg)
}

// Exists reports whether a config file is present at path.
func Exists(fsys platform.FS, path string) (bool, error) {
	_, err := fsys.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// WriteTemplate writes the commented default config to path, creating parent
// directories. It overwrites an existing file: callers decide (via the confirm
// flow) whether that is allowed.
func WriteTemplate(fsys platform.FS, path string) error {
	if err := fsys.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return fmt.Errorf("creating config directory: %w", err)
	}
	if err := fsys.WriteFile(path, []byte(Template), 0o600); err != nil {
		return fmt.Errorf("writing config: %w", err)
	}
	return nil
}

// EditorCommand picks the editor for `tw config edit`: $VISUAL, then $EDITOR,
// then the first installed of sensible-editor, editor, nano, vi. The value is
// split on spaces so settings like EDITOR="code --wait" work.
func EditorCommand(getenv func(string) string, lookPath func(string) (string, error)) ([]string, error) {
	for _, env := range []string{"VISUAL", "EDITOR"} {
		if fields := strings.Fields(getenv(env)); len(fields) > 0 {
			return fields, nil
		}
	}
	for _, name := range []string{"sensible-editor", "editor", "nano", "vi"} {
		if p, err := lookPath(name); err == nil {
			return []string{p}, nil
		}
	}
	return nil, errors.New("no editor found: set $EDITOR (e.g. export EDITOR=nano)")
}

// Backup copies the file at path to path+".bak" (replacing an older backup)
// and returns the backup path.
func Backup(fsys platform.FS, path string) (string, error) {
	data, err := fsys.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("reading config for backup: %w", err)
	}
	bak := path + ".bak"
	if err := fsys.WriteFile(bak, data, 0o600); err != nil {
		return "", fmt.Errorf("writing backup: %w", err)
	}
	return bak, nil
}
