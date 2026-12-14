// Package share is the server behind `tw share`: a temporary HTTP share of
// one file or folder, or an upload form, on the LAN.
//
// Safe by default: every URL needs a random 128-bit token in its path
// (anything else is a 404), an optional 6-digit PIN locks the share after
// a few wrong tries, symlinks are never followed, uploads never overwrite
// a file, and the server stops on expiry, after one transfer with Once, or
// when its context ends (Ctrl-C). Plain HTTP: the LAN can see the traffic.
package share

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"errors"
	"fmt"
	"io/fs"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Mode names what a share does.
const (
	ModeSend    = "send"
	ModeReceive = "receive"
)

// Stop reasons, in Summary.Reason.
const (
	ReasonExpired = "expired" // --expire reached
	ReasonOnce    = "once"    // --once: one transfer completed
	ReasonStopped = "stopped" // the context ended (Ctrl-C)
	ReasonLocked  = "locked"  // too many wrong PINs
	ReasonFull    = "full"    // receive: the total size or file count limit was reached
)

// DefaultMaxPINFailures is how many wrong PINs stop the share.
const DefaultMaxPINFailures = 5

// DefaultMaxFiles is how many files one receive share accepts.
const DefaultMaxFiles = 1000

// shutdownGrace is how long a stopping share waits for running requests.
const shutdownGrace = 5 * time.Second

// Options configure a share.
type Options struct {
	Path       string // file or folder to send (send mode)
	Receive    bool   // serve an upload form instead
	ReceiveDir string // where uploads land (receive mode); created 0700 if missing
	MaxSize    int64  // per uploaded file, in bytes
	MaxTotal   int64  // all uploads together; 0 means 10 × MaxSize
	MaxFiles   int    // files accepted; 0 means DefaultMaxFiles
	All        bool   // send: include hidden files and folders (.env, .git, .ssh) in a zip
	PIN        bool   // require a random 6-digit PIN
	Once       bool   // stop after the first complete transfer
	Expire     time.Duration

	// Owner, when set (tw runs under sudo), owns the receive folder tw
	// creates and every received file, so they belong to the user who
	// ran sudo and not to root.
	Owner *Owner

	// MaxPINFailures stops the share after that many wrong PINs; 0 means
	// DefaultMaxPINFailures.
	MaxPINFailures int
	// OnEvent is told about each transfer and wrong PIN (may be nil). It
	// is called from the HTTP handlers, so concurrently.
	OnEvent func(Event)
	// Now is the clock (tests); nil means time.Now.
	Now func() time.Time
}

// Owner is a uid and gid.
type Owner struct{ UID, GID int }

// Info describes a ready share. It is `data` of tw share's one envelope.
type Info struct {
	URL       string    `json:"url"`
	Mode      string    `json:"mode"` // send or receive
	Path      string    `json:"path"` // the shared file or folder, or the receive folder
	Name      string    `json:"name,omitempty"`
	Dir       bool      `json:"dir"`            // a folder, sent as a zip
	Size      int64     `json:"size,omitempty"` // a file's size in bytes
	PIN       string    `json:"pin,omitempty"`  // the PIN to give the other side
	ExpiresAt time.Time `json:"expires_at"`
	Once      bool      `json:"once"`
	MaxSize   int64     `json:"max_size,omitempty"`  // receive: per file
	MaxTotal  int64     `json:"max_total,omitempty"` // receive: all files together
	// SkippedHidden counts hidden entries (names starting with ".") a
	// folder zip leaves out; 0 with --all.
	SkippedHidden int `json:"skipped_hidden"`
}

// Event is one thing that happened while serving.
type Event struct {
	Kind   string // download, upload, rejected, pin_failed
	Name   string
	Bytes  int64
	Remote string
	Err    string
}

// Event kinds.
const (
	EventDownload  = "download"
	EventUpload    = "upload"
	EventRejected  = "rejected" // an upload refused (too large, interrupted)
	EventPINFailed = "pin_failed"
)

// Upload is one received file.
type Upload struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	Bytes int64  `json:"bytes"`
}

// Summary is what happened, returned when the server stops.
type Summary struct {
	Reason    string   `json:"reason"`
	Downloads int      `json:"downloads"`
	Uploads   []Upload `json:"uploads"`
}

// Server is one share. Create it with New, then call Serve.
type Server struct {
	opts     Options
	token    string // the secret URL path segment
	pin      string // "" without --pin
	session  string // cookie value proving the PIN was entered
	deadline time.Time
	info     Info // filled by New, URL by Serve

	mu       sync.Mutex
	failures int
	finished bool // Once: a transfer completed; later requests are refused
	summary  Summary
	stop     chan string // a handler asks Serve to stop, with the reason
	stopOnce sync.Once

	// Receive bookkeeping, under mu.
	used  int64           // bytes written by uploads that were not removed
	files int             // files kept or being written
	temps map[string]bool // upload temp files not yet moved to their name

	active int // running handlers (under mu): Serve waits for them
}

// lchown is os.Lchown; tests replace it to see what would be chowned.
var lchown = os.Lchown

// New checks the options and creates the share's secrets.
func New(opts Options) (*Server, error) {
	if opts.Expire <= 0 {
		return nil, errors.New("the expiry must be more than 0")
	}
	if opts.MaxPINFailures <= 0 {
		opts.MaxPINFailures = DefaultMaxPINFailures
	}
	if opts.MaxFiles <= 0 {
		opts.MaxFiles = DefaultMaxFiles
	}
	if opts.MaxTotal <= 0 {
		opts.MaxTotal = 10 * opts.MaxSize
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	s := &Server{opts: opts, stop: make(chan string, 1), summary: Summary{Uploads: []Upload{}}, temps: map[string]bool{}}

	var err error
	if opts.Receive {
		err = s.prepareReceive()
	} else {
		err = s.prepareSend()
	}
	if err != nil {
		return nil, err
	}
	if s.token, err = randomToken(); err != nil {
		return nil, err
	}
	if s.session, err = randomToken(); err != nil {
		return nil, err
	}
	if opts.PIN {
		if s.pin, err = randomPIN(); err != nil {
			return nil, err
		}
	}
	s.deadline = opts.Now().Add(opts.Expire)
	s.info.PIN, s.info.ExpiresAt, s.info.Once = s.pin, s.deadline.UTC().Truncate(time.Second), opts.Once
	return s, nil
}

func (s *Server) prepareSend() error {
	path, err := filepath.Abs(s.opts.Path)
	if err != nil {
		return err
	}
	// Lstat, not Stat: a symlink given as the share itself is refused, so
	// tw never serves something other than what the user named.
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	s.opts.Path = path
	s.info = Info{Mode: ModeSend, Path: path, Name: filepath.Base(path)}
	switch {
	case fi.Mode()&fs.ModeSymlink != 0:
		return fmt.Errorf("%s is a symlink: share its target instead (symlinks are never followed)", path)
	case fi.IsDir():
		// The folder's name is the top folder inside the zip; "/" has none.
		if top := filepath.Base(path); !fs.ValidPath(top) || top == "." {
			return fmt.Errorf("refusing to share %s: share a folder inside it", path)
		}
		s.info.Dir = true
		s.info.Name += ".zip"
		if !s.opts.All {
			s.info.SkippedHidden = countHidden(path)
		}
	case fi.Mode().IsRegular():
		s.info.Size = fi.Size()
	default:
		return fmt.Errorf("%s is not a regular file or a folder", path)
	}
	return nil
}

func (s *Server) prepareReceive() error {
	if s.opts.MaxSize <= 0 {
		return errors.New("the maximum upload size must be more than 0")
	}
	dir, err := filepath.Abs(s.opts.ReceiveDir)
	if err != nil {
		return err
	}
	created, err := mkdirAll(dir)
	if err != nil {
		return err
	}
	// Under sudo every folder tw created (~/Downloads too, on a fresh
	// account) goes to the user, not only the last one.
	if o := s.opts.Owner; o != nil {
		for _, d := range created {
			_ = lchown(d, o.UID, o.GID)
		}
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a folder", dir)
	}
	s.opts.ReceiveDir = dir
	s.info = Info{Mode: ModeReceive, Path: dir, Dir: true, MaxSize: s.opts.MaxSize, MaxTotal: s.opts.MaxTotal}
	return nil
}

// mkdirAll is os.MkdirAll(dir, 0o700) one level at a time, returning the
// folders it created, top first.
func mkdirAll(dir string) ([]string, error) {
	var missing []string
	for d := dir; ; d = filepath.Dir(d) {
		if _, err := os.Lstat(d); err == nil {
			break
		} else if !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		missing = append(missing, d)
		if filepath.Dir(d) == d {
			break
		}
	}
	var created []string
	for i := len(missing) - 1; i >= 0; i-- {
		err := os.Mkdir(missing[i], 0o700)
		if errors.Is(err, fs.ErrExist) {
			continue // made by someone else in the meantime
		}
		if err != nil {
			return created, err
		}
		created = append(created, missing[i])
	}
	return created, nil
}

// hidden reports whether a file or folder name is hidden (".env", ".git").
func hidden(name string) bool { return strings.HasPrefix(name, ".") }

// countHidden counts the hidden entries a zip of dir leaves out: a hidden
// folder counts once (it is not entered). Symlinks are not counted: they
// are always left out.
func countHidden(dir string) int {
	n := 0
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == dir {
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 || !hidden(d.Name()) {
			return nil
		}
		n++
		if d.IsDir() {
			return fs.SkipDir
		}
		return nil
	})
	return n
}

// Token is the secret path segment (for tests).
func (s *Server) Token() string { return s.token }

// PIN is the PIN, "" without one.
func (s *Server) PIN() string { return s.pin }

// Info describes the share as served at addr (the listener's address).
func (s *Server) Info(addr net.Addr) Info {
	info := s.info
	info.URL = URL(addr, s.token)
	return info
}

// URL is the share's address: http://host:port/<token>/.
func URL(addr net.Addr, token string) string {
	host, port := addr.String(), ""
	if tcp, ok := addr.(*net.TCPAddr); ok {
		host, port = tcp.IP.String(), strconv.Itoa(tcp.Port)
	} else if h, p, err := net.SplitHostPort(addr.String()); err == nil {
		host, port = h, p
	}
	return "http://" + net.JoinHostPort(host, port) + "/" + token + "/"
}

// Serve serves the share on ln until it expires, Once is satisfied, too
// many wrong PINs were entered, the receive limits are reached, or ctx
// ends. It always closes ln, and returns only after every request
// handler has finished and leftover upload temp files are removed.
func (s *Server) Serve(ctx context.Context, ln net.Listener) (Summary, error) {
	ctx, cancel := context.WithDeadline(ctx, s.deadline)
	defer cancel()

	srv := &http.Server{
		Handler: s.Handler(),
		// Slow clients may not hold a connection open without sending
		// headers. There is no read/write timeout: a large transfer may
		// take long, and expiry or Ctrl-C ends it anyway.
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       30 * time.Second,
		// Requests see ctx: at expiry or Ctrl-C, running transfers stop
		// reading and writing (see ctxReader) and their handlers return.
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()

	var reason string
	var serveErr error
	select {
	case reason = <-s.stop:
	case <-ctx.Done():
		reason = ReasonStopped
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			reason = ReasonExpired
		}
	case serveErr = <-errc:
	}
	// Shutdown stops accepting and lets running requests finish (a
	// handler must never call it itself: it would wait for its own
	// request). It also waits up to 5 s for connections that were opened
	// but sent no request yet, so tw only waits for its own handlers, plus
	// a moment for their last bytes to leave, then closes everything.
	shutdownDone := make(chan struct{})
	go func() {
		// ctx is already cancelled here (that is often why we stop), so the
		// grace period gets a fresh deadline that keeps ctx's values.
		grace, cancelGrace := context.WithTimeout(context.WithoutCancel(ctx), shutdownGrace)
		defer cancelGrace()
		_ = srv.Shutdown(grace)
		close(shutdownDone)
	}()
	s.waitHandlers()
	select {
	case <-shutdownDone:
	case <-time.After(time.Second):
	}
	_ = srv.Close()
	<-shutdownDone
	if serveErr == nil {
		if err := <-errc; err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr = err
		}
	}
	s.removeTemps()
	return s.result(reason), serveErr
}

// waitHandlers waits for running handlers, at most shutdownGrace: after
// the deadlines moved (see serveHTTP) or Close, they return quickly. A
// plain counter checked every few milliseconds, rather than a WaitGroup:
// a request may still arrive while Serve is waiting.
func (s *Server) waitHandlers() {
	deadline := time.Now().Add(shutdownGrace)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		n := s.active
		s.mu.Unlock()
		if n == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// removeTemps deletes upload temp files a cut-off handler left behind.
func (s *Server) removeTemps() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for name := range s.temps {
		_ = os.Remove(filepath.Join(s.opts.ReceiveDir, name))
		delete(s.temps, name)
	}
}

func (s *Server) result(reason string) Summary {
	s.mu.Lock()
	defer s.mu.Unlock()
	sum := s.summary
	sum.Reason = reason
	sum.Uploads = append([]Upload{}, s.summary.Uploads...)
	return sum
}

// requestStop asks Serve to stop; only the first reason counts.
func (s *Server) requestStop(reason string) {
	s.stopOnce.Do(func() { s.stop <- reason })
}

func (s *Server) event(e Event) {
	if s.opts.OnEvent != nil {
		s.opts.OnEvent(e)
	}
}

// randomToken is 128 random bits from crypto/rand, as 26 lowercase base32
// characters (short enough for a QR code, safe in a URL).
func randomToken() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b)), nil
}

// randomPIN is 6 random digits from crypto/rand.
func randomPIN() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%06d", n.Int64()), nil
}
