package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"
	"rsc.io/qr"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/output"
	netinfo "github.com/shariffcc/toolwright/internal/tools/net"
	"github.com/shariffcc/toolwright/internal/tools/share"
	"github.com/shariffcc/toolwright/internal/units"
)

type shareFlags struct {
	bind    string
	pin     bool
	once    bool
	expire  string
	receive bool
	maxSize string
	// maxTotal caps all uploads of one share together.
	maxTotal string
	all      bool
}

func newShareCmd(a *app) *cobra.Command {
	var f shareFlags
	cmd := &cobra.Command{
		Use:   "share <file|dir> | share --receive [dir]",
		Short: "Share a file or folder on the LAN for a few minutes, or receive files",
		Long: "Serve one file, or a folder as a zip, to a phone or another computer on\n" +
			"your network. The URL holds a random 128-bit token (anything else is a\n" +
			"404); --pin adds a 6-digit PIN. It binds to the address of the default-route\n" +
			"interface only (never 0.0.0.0) on a random port, and stops after --expire,\n" +
			"after one complete download with --once, or on Ctrl-C. Symlinks are never\n" +
			"followed. --receive serves an upload form instead; files land in the folder\n" +
			"(default [share] receive_dir) and never overwrite anything.\n" +
			"Plain HTTP: anyone on the same network can see what is transferred.",
		Example: "  tw share report.pdf\n  tw share ~/Photos/trip --pin --once\n" +
			"  tw share --receive\n  tw share notes.txt --bind 127.0.0.1 --expire 2m",
		Args: usageArgs(cobra.MaximumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.shareRun(cmd.Context(), args, f)
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&f.bind, "bind", "", "address to listen on instead of the LAN address (never 0.0.0.0)")
	fl.BoolVar(&f.pin, "pin", false, "require a random 6-digit PIN (shown with the URL)")
	fl.BoolVar(&f.once, "once", false, "stop after the first complete download (or upload)")
	fl.StringVar(&f.expire, "expire", "", "stop after this long (default [share] expire, 10m)")
	fl.BoolVar(&f.receive, "receive", false, "serve an upload form; files land in [dir]")
	fl.StringVar(&f.maxSize, "max-size", "", "with --receive: largest file accepted (default [share] max_size, 2G)")
	fl.StringVar(&f.maxTotal, "max-total", "", "with --receive: all files together (default 10 × --max-size); the share stops when reached")
	fl.BoolVar(&f.all, "all", false, "for a folder: include hidden files and folders (.env, .git, .ssh...)")
	return cmd
}

// shareDryRun is `data` for --dry-run: what would be shared, nothing served.
type shareDryRun struct {
	Mode   string `json:"mode"`
	Path   string `json:"path"`
	Bind   string `json:"bind"`
	DryRun bool   `json:"dry_run"`
}

func (a *app) shareRun(ctx context.Context, args []string, f shareFlags) error {
	cfg, err := a.config()
	if err != nil {
		return err
	}
	opts := share.Options{PIN: f.pin, Once: f.once, Receive: f.receive, All: f.all, OnEvent: a.shareEvents()}

	opts.Expire = cfg.ShareExpire()
	if f.expire != "" {
		if opts.Expire, err = units.ParseDuration(f.expire); err != nil {
			return apperr.Usage("--expire: %v", err)
		}
	}
	if opts.Expire <= 0 {
		return apperr.Usage("--expire must be more than 0")
	}

	switch {
	case f.receive:
		opts.ReceiveDir = a.id.ExpandHome(cfg.Share.ReceiveDir)
		if len(args) == 1 {
			opts.ReceiveDir = a.id.ExpandHome(args[0])
		}
		opts.MaxSize = cfg.ShareMaxSize()
		if f.maxSize != "" {
			if opts.MaxSize, err = units.ParseSize(f.maxSize); err != nil {
				return apperr.Usage("--max-size: %v", err)
			}
		}
		if opts.MaxSize <= 0 {
			return apperr.Usage("--max-size must be more than 0")
		}
		opts.MaxTotal = 10 * opts.MaxSize
		if f.maxTotal != "" {
			if opts.MaxTotal, err = units.ParseSize(f.maxTotal); err != nil {
				return apperr.Usage("--max-total: %v", err)
			}
		}
		if opts.MaxTotal < opts.MaxSize {
			return apperr.Usage("--max-total must be at least --max-size")
		}
		if f.all {
			return apperr.Usage("--all is for sharing a folder, not --receive")
		}
		// Under sudo, uploads land in the user's home: they get the files.
		if uid, gid, ok := a.snapshotSudoOwner(); ok {
			opts.Owner = &share.Owner{UID: uid, GID: gid}
		}
	case f.maxSize != "" || f.maxTotal != "":
		return apperr.Usage("--max-size and --max-total are for --receive")
	case len(args) == 0:
		return apperr.Usage("give a file or folder to share, or --receive")
	default:
		opts.Path = args[0]
	}

	addr, err := a.shareAddress(f.bind)
	if err != nil {
		return err
	}
	if a.flags.DryRun {
		// Nothing is created or served, not even the receive folder.
		path := opts.Path
		mode := share.ModeSend
		if f.receive {
			path, mode = opts.ReceiveDir, share.ModeReceive
		}
		res := shareDryRun{Mode: mode, Path: path, Bind: addr.String(), DryRun: true}
		return a.emit(result{Data: res, Human: func(r *output.Renderer) {
			r.Note("dry run: would %s %s on %s for %s", mode, path, addr, opts.Expire)
		}})
	}

	srv, err := share.New(opts)
	if err != nil {
		return shareErr(err)
	}
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", net.JoinHostPort(addr.String(), "0")) // port 0: a random free port
	if err != nil {
		return apperr.Wrap(apperr.CodeInternal, err, "listening on %s", addr)
	}
	info := srv.Info(ln.Addr())
	code := ""
	if a.out.Mode() != output.ModeJSON && isTerminal(a.stdout) {
		code, _ = shareQR(info.URL) // a QR that cannot be made is simply left out
	}
	// The one envelope (with --json) is printed now, while serving starts.
	if err := a.emit(result{Data: info, Human: func(r *output.Renderer) { renderShareReady(r, info, code, time.Local) }}); err != nil {
		_ = ln.Close()
		return err
	}
	sum, err := srv.Serve(ctx, ln)
	if err != nil {
		return apperr.Wrap(apperr.CodeInternal, err, "serving")
	}
	renderShareStopped(a.out, sum)
	return nil
}

// shareAddress picks the listen address: --bind, or the LAN address of
// the default-route interface.
func (a *app) shareAddress(bind string) (netip.Addr, error) {
	if bind != "" {
		addr, err := share.ParseBind(bind)
		if err != nil {
			return addr, apperr.Usage("%s", err.Error())
		}
		return addr, nil
	}
	route, err := a.fs.ReadFile("/proc/net/route")
	if err != nil {
		return netip.Addr{}, apperr.Wrap(apperr.CodeInternal, err, "finding the LAN address (use --bind)")
	}
	ifaces, err := netinfo.SystemInterfaces()
	if err != nil {
		return netip.Addr{}, apperr.Wrap(apperr.CodeInternal, err, "finding the LAN address (use --bind)")
	}
	addr, err := share.LANAddress(route, ifaces)
	if err != nil {
		return addr, apperr.New(apperr.CodeNotFound, "%v: give an address with --bind (e.g. --bind 127.0.0.1)", err)
	}
	return addr, nil
}

func shareErr(err error) error {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return apperr.Wrap(apperr.CodeNotFound, err, "")
	case errors.Is(err, fs.ErrPermission):
		return apperr.Wrap(apperr.CodePermissionDenied, err, "")
	}
	return apperr.Usage("%s", err.Error())
}

// shareEvents prints each transfer on stderr as it happens. Handlers run
// concurrently, so the printing is serialized with a mutex.
func (a *app) shareEvents() func(share.Event) {
	var mu sync.Mutex
	return func(e share.Event) {
		mu.Lock()
		defer mu.Unlock()
		switch e.Kind {
		case share.EventDownload:
			a.out.Success("sent %s (%s) to %s", e.Name, units.FormatSize(e.Bytes), shareHost(e.Remote))
		case share.EventUpload:
			a.out.Success("received %s (%s) from %s", e.Name, units.FormatSize(e.Bytes), shareHost(e.Remote))
		case share.EventRejected:
			a.out.Warn("refused an upload from %s: %s", shareHost(e.Remote), e.Err)
		case share.EventPINFailed:
			a.out.Warn("wrong PIN from %s", shareHost(e.Remote))
		}
	}
}

func shareHost(remote string) string {
	if h, _, err := net.SplitHostPort(remote); err == nil {
		return h
	}
	return remote
}

func renderShareReady(r *output.Renderer, info share.Info, code string, loc *time.Location) {
	what := info.Name
	switch {
	case info.Mode == share.ModeReceive:
		what = "an upload form for " + info.Path
	case !info.Dir:
		what += " (" + units.FormatSize(info.Size) + ")"
	}
	until := "until " + info.ExpiresAt.In(loc).Format("15:04:05")
	if info.Once {
		until += ", once"
	}
	r.Line("Sharing %s %s", what, until)
	r.Line("  %s", info.URL)
	if info.PIN != "" {
		r.Line("  PIN: %s", info.PIN)
	}
	if code != "" {
		r.Line("%s", strings.TrimRight(code, "\n"))
	}
	if info.Mode == share.ModeReceive {
		r.Line("Files land in %s (at most %s each, %s in all; never overwritten)", info.Path,
			units.FormatSize(info.MaxSize), units.FormatSize(info.MaxTotal))
	}
	if info.SkippedHidden > 0 {
		r.Line("Skipped %d hidden entries (.env, .git...; --all includes them)", info.SkippedHidden)
	}
	r.Note("plain HTTP: anyone on this network can see the transfer. Ctrl-C stops sharing")
}

func renderShareStopped(r *output.Renderer, sum share.Summary) {
	why := map[string]string{
		share.ReasonExpired: "expired", share.ReasonOnce: "done (--once)",
		share.ReasonStopped: "stopped", share.ReasonLocked: "stopped after too many wrong PINs",
		share.ReasonFull: "stopped: the upload limit (--max-total or 1000 files) was reached",
	}[sum.Reason]
	if sum.Reason == share.ReasonLocked {
		r.Warn("share %s", why)
		return
	}
	r.Note("share %s: %d download(s), %d upload(s)", why, sum.Downloads, len(sum.Uploads))
}

// shareQR draws a QR code of text with half-block characters: each
// character is two modules, top and bottom. Light modules are drawn (█)
// and dark ones left blank, which reads right on the usual dark terminal
// background; a 2-module light border keeps it scannable.
func shareQR(text string) (string, error) {
	c, err := qr.Encode(text, qr.L)
	if err != nil {
		return "", fmt.Errorf("encoding QR code: %w", err)
	}
	const border = 2
	light := func(x, y int) bool {
		switch {
		case x < -border || y < -border || x >= c.Size+border || y >= c.Size+border:
			return false // outside the border: the terminal's background
		case x < 0 || y < 0 || x >= c.Size || y >= c.Size:
			return true // the border itself
		}
		return !c.Black(x, y)
	}
	var b strings.Builder
	for y := -border; y < c.Size+border; y += 2 {
		for x := -border; x < c.Size+border; x++ {
			top, bottom := light(x, y), light(x, y+1)
			switch {
			case top && bottom:
				b.WriteString("█")
			case top:
				b.WriteString("▀")
			case bottom:
				b.WriteString("▄")
			default:
				b.WriteString(" ")
			}
		}
		b.WriteString("\n")
	}
	return b.String(), nil
}
