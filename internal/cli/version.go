package cli

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/output"
	netinfo "github.com/shariffcc/toolwright/internal/tools/net"
	"github.com/shariffcc/toolwright/internal/tools/release"
	"github.com/shariffcc/toolwright/internal/version"
)

// Package variables so tests can point --check at an httptest server and
// a fake executable path. Nothing else changes them.
var (
	versionReleasesURL = release.DefaultBaseURL
	versionExecutable  = os.Executable
	versionHTTPClient  *http.Client // nil = release's default client
)

// versionCheckData is `tw version --check --json`'s data: the usual
// version fields (embedded, so they stay at the top level) plus "check".
type versionCheckData struct {
	version.Info
	Check release.Check `json:"check"`
}

func newVersionCmd(a *app) *cobra.Command {
	var check bool
	cmd := &cobra.Command{
		Use:   "version",
		Short: "Print version and build information",
		Long: "Print the version, commit, build date, Go version and platform.\n" +
			"--check asks GitHub for the latest release (only when you run it) and\n" +
			"says how to upgrade for the way tw was installed.",
		Args: usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			v := version.Get()
			a.printBanner("v" + v.Version)
			if !check {
				return a.emit(result{
					Data:  v,
					Human: func(r *output.Renderer) { renderVersionInfo(r, v) },
				})
			}
			stop := a.out.Spinner("checking for a newer release")
			c, err := a.versionCheck(cmd.Context(), v.Version)
			stop()
			if err != nil {
				return err
			}
			return a.emit(result{
				Data: versionCheckData{Info: v, Check: c},
				Human: func(r *output.Renderer) {
					renderVersionInfo(r, v)
					r.Blank()
					renderVersionCheck(r, c)
				},
			})
		},
	}
	cmd.Flags().BoolVar(&check, "check", false, "ask GitHub whether a newer release exists and how to upgrade")
	return cmd
}

// versionCheck fetches the latest release and detects the install method.
// It never needs the config, so it works with a broken config file.
func (a *app) versionCheck(ctx context.Context, current string) (release.Check, error) {
	fetchCtx, cancel := context.WithTimeout(ctx, release.DefaultTimeout)
	defer cancel()
	latest, err := release.Fetch(fetchCtx, release.Deps{BaseURL: versionReleasesURL, Client: versionHTTPClient}, "toolwright/"+current)
	switch {
	case errors.Is(err, context.Canceled):
		return release.Check{}, err // Ctrl-C: reported as aborted
	case errors.Is(err, release.ErrHTTP):
		return release.Check{}, apperr.Wrap(apperr.CodeInternal, err, "checking for updates")
	case netinfo.NoNetwork(a.fs, err):
		return release.Check{}, apperr.Wrap(apperr.CodeNetworkUnavailable, err, "network unavailable: could not reach GitHub to check for updates")
	case err != nil:
		// The network works but the request failed (TLS error, refused,
		// timeout with a default route): say why.
		return release.Check{}, apperr.Wrap(apperr.CodeInternal, err, "checking for updates")
	}
	exe, err := versionExecutable()
	if err == nil {
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			exe = resolved // /usr/bin/toolwright -> /usr/bin/tw, the path dpkg knows
		}
	}
	install := release.DetectInstall(ctx, release.InstallDeps{FS: a.fs, Runner: a.runner}, exe)
	return release.NewCheck(current, latest, install), nil
}

func renderVersionInfo(r *output.Renderer, v version.Info) {
	r.Title("tw " + v.Version)
	r.KVs([]output.KV{
		{Key: "commit", Value: v.Commit},
		{Key: "built", Value: v.Date},
		{Key: "go", Value: v.GoVersion},
		{Key: "platform", Value: v.Platform},
	})
}

func renderVersionCheck(r *output.Renderer, c release.Check) {
	latest := c.Latest.Version
	if !c.Latest.PublishedAt.IsZero() {
		latest += " (" + c.Latest.PublishedAt.Format(time.DateOnly) + ")"
	}
	pairs := []output.KV{{Key: "latest", Value: latest}}
	upgrade := false
	switch c.Status {
	case release.StatusUpToDate:
		pairs = append(pairs, output.KV{Key: "status", Value: r.Status(output.LevelOK, "up to date")})
	case release.StatusNewer:
		pairs = append(pairs, output.KV{Key: "status", Value: "newer than the latest release"})
	case release.StatusDev:
		pairs = append(pairs, output.KV{Key: "status", Value: r.Status(output.LevelWarn, "development build, not comparable")})
		upgrade = true
	default:
		pairs = append(pairs, output.KV{Key: "status", Value: r.Status(output.LevelWarn, "update available: "+c.Current+" -> "+c.Latest.Version)})
		upgrade = true
	}
	pairs = append(pairs, output.KV{Key: "installed", Value: c.Install.Method + " (" + c.Install.Executable + ")"})
	if upgrade {
		pairs = append(pairs, output.KV{Key: "upgrade", Value: c.Install.Upgrade})
	}
	if c.Latest.URL != "" {
		pairs = append(pairs, output.KV{Key: "release", Value: c.Latest.URL})
	}
	r.KVs(pairs)
}
