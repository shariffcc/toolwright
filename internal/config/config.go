// Package config loads and validates ~/.config/toolwright/config.toml.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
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
	MCP     MCP     `toml:"mcp" json:"mcp"`     // v1.1
	Repos   Repos   `toml:"repos" json:"repos"` // v1.2
	Net     Net     `toml:"net" json:"net"`     // v1.2
	DNS     DNS     `toml:"dns" json:"dns"`     // v1.2
	Share   Share   `toml:"share" json:"share"` // v1.2
	Dupes   Dupes   `toml:"dupes" json:"dupes"` // v1.2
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
	// TrashOlderThan: Trash items deleted longer ago than this are offered
	// by `tw clean --only trash` (v1.2).
	TrashOlderThan string `toml:"trash_older_than" json:"trash_older_than"`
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
	// LogsAllow lists extra folders (besides /var/log) whose files the MCP
	// logs tool may read (v1.2).
	LogsAllow []string `toml:"logs_allow" json:"logs_allow"`
	// AllowPrivateTargets lets the MCP http and dns tools reach loopback,
	// link-local (cloud metadata), private and unspecified addresses (v1.2).
	// Off by default: an agent must not probe the local network.
	AllowPrivateTargets bool `toml:"allow_private_targets" json:"allow_private_targets"`
}

// Repos configures `tw repos` (v1.2).
type Repos struct {
	// ProtectedBranches are never deleted by `tw repos prune`.
	ProtectedBranches []string `toml:"protected_branches" json:"protected_branches"`
}

// Net configures `tw net` (v1.2).
type Net struct {
	PublicIPURL    string   `toml:"public_ip_url" json:"public_ip_url"`
	PublicIP6URL   string   `toml:"public_ip6_url" json:"public_ip6_url"`
	LatencyTargets []string `toml:"latency_targets" json:"latency_targets"` // host:port, timed as a TCP connect
}

// DNS configures `tw dns` (v1.2).
type DNS struct {
	// Resolvers to compare, as IP or IP:port. Empty means the built-in list.
	Resolvers []string `toml:"resolvers" json:"resolvers"`
}

// Share configures `tw share` (v1.2).
type Share struct {
	Expire     string `toml:"expire" json:"expire"`           // duration, e.g. "10m"
	ReceiveDir string `toml:"receive_dir" json:"receive_dir"` // where --receive stores uploads
	MaxSize    string `toml:"max_size" json:"max_size"`       // per-file upload cap, e.g. "2G"
}

// Dupes configures `tw dupes` (v1.2).
type Dupes struct {
	MinSize string `toml:"min_size" json:"min_size"` // files smaller than this are ignored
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
			TrashOlderThan:       "30d",
		},
		SSL: SSL{
			Domains:  []string{},
			WarnDays: 14,
		},
		MCP: MCP{
			MaxOutput: "32K",
			LogsAllow: []string{},
		},
		Repos: Repos{
			ProtectedBranches: []string{"main", "master", "develop", "trunk"},
		},
		Net: Net{
			PublicIPURL:    "https://api.ipify.org",
			PublicIP6URL:   "https://api6.ipify.org",
			LatencyTargets: []string{"1.1.1.1:443", "8.8.8.8:443"},
		},
		DNS: DNS{
			Resolvers: []string{},
		},
		Share: Share{
			Expire:     "10m",
			ReceiveDir: "~/Downloads/tw-share",
			MaxSize:    "2G",
		},
		Dupes: Dupes{
			MinSize: "1M",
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

// TrashAge returns clean.trash_older_than as a duration.
func (c Config) TrashAge() time.Duration {
	d, _ := units.ParseDuration(c.Clean.TrashOlderThan)
	return d
}

// ShareExpire returns share.expire as a duration.
func (c Config) ShareExpire() time.Duration {
	d, _ := units.ParseDuration(c.Share.Expire)
	return d
}

// ShareMaxSize returns share.max_size in bytes.
func (c Config) ShareMaxSize() int64 {
	n, _ := units.ParseSize(c.Share.MaxSize)
	return n
}

// DupesMinSize returns dupes.min_size in bytes.
func (c Config) DupesMinSize() int64 {
	n, _ := units.ParseSize(c.Dupes.MinSize)
	return n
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
	return c.validateV12()
}

// validateV12 checks the sections added in v1.2. It is split out only to
// keep Validate short.
func (c Config) validateV12() error {
	if d, err := units.ParseDuration(c.Clean.TrashOlderThan); err != nil {
		return fmt.Errorf("clean.trash_older_than: %w", err)
	} else if d <= 0 {
		return fmt.Errorf("clean.trash_older_than must be more than 0")
	}
	for _, u := range []struct{ key, val string }{
		{"net.public_ip_url", c.Net.PublicIPURL},
		{"net.public_ip6_url", c.Net.PublicIP6URL},
	} {
		// Empty turns the lookup off; anything else must be an http(s) URL.
		if u.val != "" && !strings.HasPrefix(u.val, "https://") && !strings.HasPrefix(u.val, "http://") {
			return fmt.Errorf("%s must be an http:// or https:// URL (got %q)", u.key, u.val)
		}
	}
	for _, t := range c.Net.LatencyTargets {
		if _, _, err := net.SplitHostPort(t); err != nil {
			return fmt.Errorf("net.latency_targets: %q is not host:port", t)
		}
	}
	for _, r := range c.DNS.Resolvers {
		if !validResolver(r) {
			return fmt.Errorf("dns.resolvers: %q is not an IP address or IP:port", r)
		}
	}
	if d, err := units.ParseDuration(c.Share.Expire); err != nil {
		return fmt.Errorf("share.expire: %w", err)
	} else if d <= 0 {
		return fmt.Errorf("share.expire must be more than 0")
	}
	if c.Share.ReceiveDir == "" {
		return fmt.Errorf("share.receive_dir must not be empty")
	}
	if n, err := units.ParseSize(c.Share.MaxSize); err != nil {
		return fmt.Errorf("share.max_size: %w", err)
	} else if n <= 0 {
		return fmt.Errorf("share.max_size must be more than 0")
	}
	if _, err := units.ParseSize(c.Dupes.MinSize); err != nil {
		return fmt.Errorf("dupes.min_size: %w", err)
	}
	return nil
}

// validResolver accepts "1.1.1.1", "2606:4700::1111", "1.1.1.1:53" and
// "[2606:4700::1111]:53". netip parses without any DNS lookup.
func validResolver(s string) bool {
	if _, err := netip.ParseAddr(s); err == nil {
		return true
	}
	_, err := netip.ParseAddrPort(s)
	return err == nil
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
