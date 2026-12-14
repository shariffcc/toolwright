package share

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/netip"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	netinfo "github.com/shariffcc/toolwright/internal/tools/net"
)

// running is a share served on 127.0.0.1 for one test.
type running struct {
	srv  *Server
	url  string // http://127.0.0.1:port/<token>/
	base string // http://127.0.0.1:port
	done chan Summary
	stop context.CancelFunc
}

func start(t *testing.T, opts Options) *running {
	t.Helper()
	if opts.Expire == 0 {
		opts.Expire = 10 * time.Second
	}
	srv, err := New(opts)
	require.NoError(t, err)
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0") // loopback only, a random port
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan Summary, 1)
	go func() {
		sum, err := srv.Serve(ctx, ln)
		assert.NoError(t, err)
		done <- sum
	}()
	info := srv.Info(ln.Addr())
	t.Cleanup(cancel)
	return &running{srv: srv, url: info.URL, base: "http://" + ln.Addr().String(), done: done, stop: cancel}
}

func (r *running) wait(t *testing.T) Summary {
	t.Helper()
	select {
	case s := <-r.done:
		return s
	case <-time.After(5 * time.Second):
		t.Fatal("the share did not stop")
		return Summary{}
	}
}

// send makes a request with a context (the noctx linter wants one).
func send(c *http.Client, method, u, contentType string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(context.Background(), method, u, body)
	if err != nil {
		return nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	return c.Do(req)
}

// client never follows redirects, so tests see each answer.
func client() *http.Client {
	jar, _ := cookiejar.New(nil)
	return &http.Client{
		Jar: jar, Timeout: 5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func get(t *testing.T, c *http.Client, u string) (int, string) {
	t.Helper()
	resp, err := send(c, http.MethodGet, u, "", nil)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(body)
}

func tempFile(t *testing.T, name, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(p, []byte(content), 0o644))
	return p
}

// otherFirst changes the token's first character: a wrong token of the
// right length.
func otherFirst(tok string) string {
	if tok[0] == 'a' {
		return "b" + tok[1:]
	}
	return "a" + tok[1:]
}

func TestTokenIsRequired(t *testing.T) {
	r := start(t, Options{Path: tempFile(t, "notes.txt", "hello share")})
	c := client()
	for _, u := range []string{r.base + "/", r.base + "/notes.txt", r.base + "/" + otherFirst(r.srv.Token()) + "/",
		r.base + "/" + r.srv.Token() + "x/", r.url + "other", r.url + "pin"} {
		code, body := get(t, c, u)
		assert.Equal(t, http.StatusNotFound, code, u)
		assert.NotContains(t, body, "hello share", u)
	}
	code, _ := get(t, c, strings.TrimSuffix(r.url, "/"))
	assert.Equal(t, http.StatusMovedPermanently, code)

	resp, err := send(c, http.MethodGet, r.url, "", nil)
	require.NoError(t, err)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "hello share", string(body))
	assert.Equal(t, `attachment; filename=notes.txt`, resp.Header.Get("Content-Disposition"))
	assert.Equal(t, "11", resp.Header.Get("Content-Length"))
	assert.Len(t, r.srv.Token(), 26, "128 bits in base32")
}

func TestPINIsRequired(t *testing.T) {
	var failed int
	r := start(t, Options{Path: tempFile(t, "secret.txt", "the data"), PIN: true,
		OnEvent: func(e Event) {
			if e.Kind == EventPINFailed {
				failed++
			}
		}})
	pin := r.srv.PIN()
	require.Len(t, pin, 6)
	c := client()

	code, body := get(t, c, r.url)
	assert.Equal(t, http.StatusOK, code)
	assert.Contains(t, body, `name="pin"`)
	assert.NotContains(t, body, "the data")

	wrong := "000000"
	if pin == wrong {
		wrong = "111111"
	}
	resp, err := send(c, http.MethodPost, r.url+"pin", "application/x-www-form-urlencoded", strings.NewReader(url.Values{"pin": {wrong}}.Encode()))
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	assert.Equal(t, 1, failed)

	// A cookie that is not the session does not help.
	u, _ := url.Parse(r.url)
	c.Jar.SetCookies(u, []*http.Cookie{{Name: cookieName, Value: "guess", Path: u.Path}})
	_, body = get(t, c, r.url)
	assert.NotContains(t, body, "the data")

	resp, err = send(c, http.MethodPost, r.url+"pin", "application/x-www-form-urlencoded", strings.NewReader(url.Values{"pin": {pin}}.Encode()))
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, http.StatusSeeOther, resp.StatusCode)
	code, body = get(t, c, r.url)
	assert.Equal(t, http.StatusOK, code)
	assert.Equal(t, "the data", body)
}

func TestPINLockout(t *testing.T) {
	r := start(t, Options{Path: tempFile(t, "f", "x"), PIN: true, MaxPINFailures: 3})
	c := client()
	wrong := "000000"
	if r.srv.PIN() == wrong {
		wrong = "111111"
	}
	codes := []int{}
	for range 3 {
		resp, err := send(c, http.MethodPost, r.url+"pin", "application/x-www-form-urlencoded", strings.NewReader(url.Values{"pin": {wrong}}.Encode()))
		require.NoError(t, err)
		resp.Body.Close()
		codes = append(codes, resp.StatusCode)
	}
	assert.Equal(t, []int{401, 401, 403}, codes)
	assert.Equal(t, ReasonLocked, r.wait(t).Reason)
}

func TestZipExcludesSymlinks(t *testing.T) {
	outside := tempFile(t, "outside.txt", "OUTSIDE SECRET")
	dir := filepath.Join(t.TempDir(), "project")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "sub"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("aaa"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "sub", "b.txt"), []byte("bbb"), 0o644))
	require.NoError(t, os.Symlink(outside, filepath.Join(dir, "escape.txt")))
	require.NoError(t, os.Symlink("../a.txt", filepath.Join(dir, "sub", "inside.txt")))
	require.NoError(t, os.Symlink(filepath.Dir(outside), filepath.Join(dir, "linkdir")))
	require.NoError(t, syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o644))

	r := start(t, Options{Path: dir})
	resp, err := send(client(), http.MethodGet, r.url, "", nil)
	require.NoError(t, err)
	data, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	require.NoError(t, err)
	assert.Equal(t, "application/zip", resp.Header.Get("Content-Type"))
	assert.Contains(t, resp.Header.Get("Content-Disposition"), "project.zip")
	assert.NotContains(t, string(data), "OUTSIDE SECRET")

	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	require.NoError(t, err)
	var names []string
	for _, f := range zr.File {
		names = append(names, f.Name)
	}
	slices.Sort(names)
	assert.Equal(t, []string{"project/a.txt", "project/sub/", "project/sub/b.txt"}, names)
	rc, err := zr.Open("project/sub/b.txt")
	require.NoError(t, err)
	b, _ := io.ReadAll(rc)
	assert.Equal(t, "bbb", string(b))
}

func TestOnceStopsAfterOneDownload(t *testing.T) {
	r := start(t, Options{Path: tempFile(t, "f.bin", "payload"), Once: true})
	c := client()
	// HEAD is not a download.
	resp, err := send(c, http.MethodHead, r.url, "", nil)
	require.NoError(t, err)
	resp.Body.Close()
	code, body := get(t, c, r.url)
	assert.Equal(t, http.StatusOK, code)
	assert.Equal(t, "payload", body)
	sum := r.wait(t)
	assert.Equal(t, ReasonOnce, sum.Reason)
	assert.Equal(t, 1, sum.Downloads)
	resp, err = send(c, http.MethodGet, r.url, "", nil)
	if err == nil {
		resp.Body.Close()
	}
	assert.Error(t, err, "the server is gone")
}

func TestExpiryStopsTheServer(t *testing.T) {
	startAt := time.Now()
	r := start(t, Options{Path: tempFile(t, "f", "x"), Expire: 150 * time.Millisecond})
	sum := r.wait(t)
	assert.Equal(t, ReasonExpired, sum.Reason)
	assert.Less(t, time.Since(startAt), 3*time.Second)
	resp, err := send(client(), http.MethodGet, r.url, "", nil)
	if err == nil {
		resp.Body.Close()
	}
	assert.Error(t, err)
}

func TestContextCancelStops(t *testing.T) {
	r := start(t, Options{Path: tempFile(t, "f", "x")})
	r.stop()
	assert.Equal(t, ReasonStopped, r.wait(t).Reason)
}

// upload posts files (name → content) as one multipart request.
func upload(t *testing.T, u string, files [][2]string) (int, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for _, f := range files {
		w, err := mw.CreateFormFile("file", f[0])
		require.NoError(t, err)
		_, _ = w.Write([]byte(f[1]))
	}
	require.NoError(t, mw.Close())
	resp, err := send(client(), http.MethodPost, u, mw.FormDataContentType(), &buf)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	des, err := os.ReadDir(dir)
	require.NoError(t, err)
	var out []string
	for _, de := range des {
		out = append(out, de.Name())
	}
	return out
}

func TestReceiveSafeNamesAndClash(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "inbox")
	r := start(t, Options{Receive: true, ReceiveDir: dir, MaxSize: 1024})
	require.NoError(t, os.WriteFile(filepath.Join(dir, "photo.jpg"), []byte("ORIGINAL"), 0o600))

	code, body := get(t, client(), r.url)
	assert.Equal(t, http.StatusOK, code)
	assert.Contains(t, body, `enctype="multipart/form-data"`)

	code, body = upload(t, r.url, [][2]string{
		{"../../escape.txt", "1"},
		{"/etc/abs.txt", "2"},
		{`..\..\win.txt`, "3"},
		{"photo.jpg", "new photo"},
		{".bashrc", "4"},
	})
	require.Equal(t, http.StatusOK, code, body)
	assert.ElementsMatch(t, []string{"escape.txt", "abs.txt", "win.txt", "photo.jpg", "photo (1).jpg", "bashrc"}, dirNames(t, dir))
	assert.Equal(t, []string{"inbox"}, dirNames(t, parent), "nothing lands outside the folder")

	orig, _ := os.ReadFile(filepath.Join(dir, "photo.jpg"))
	assert.Equal(t, "ORIGINAL", string(orig), "never overwritten")
	got, _ := os.ReadFile(filepath.Join(dir, "photo (1).jpg"))
	assert.Equal(t, "new photo", string(got))
	fi, err := os.Stat(filepath.Join(dir, "escape.txt"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
}

func TestReceiveRejectsOversize(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "in")
	r := start(t, Options{Receive: true, ReceiveDir: dir, MaxSize: 10})
	code, _ := upload(t, r.url, [][2]string{{"exact.bin", "0123456789"}})
	assert.Equal(t, http.StatusOK, code)
	code, body := upload(t, r.url, [][2]string{{"big.bin", "0123456789X"}})
	assert.Equal(t, http.StatusRequestEntityTooLarge, code)
	assert.Contains(t, body, "larger than")
	assert.Equal(t, []string{"exact.bin"}, dirNames(t, dir), "no partial file is left")
}

func TestReceiveOnce(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "in")
	r := start(t, Options{Receive: true, ReceiveDir: dir, MaxSize: 100, Once: true})
	code, _ := upload(t, r.url, [][2]string{{"a.txt", "a"}})
	assert.Equal(t, http.StatusOK, code)
	sum := r.wait(t)
	assert.Equal(t, ReasonOnce, sum.Reason)
	require.Len(t, sum.Uploads, 1)
	assert.Equal(t, "a.txt", sum.Uploads[0].Name)
}

func TestSafeName(t *testing.T) {
	tests := map[string]string{
		"photo.jpg":              "photo.jpg",
		"../../x":                "x",
		"/etc/passwd":            "passwd",
		`C:\Users\me\doc.pdf`:    "doc.pdf",
		`..\..\win.ini`:          "win.ini",
		"a\x00b.txt":             "ab.txt",
		"line\nbreak\r.txt":      "linebreak.txt",
		"..":                     "upload",
		".":                      "upload",
		"":                       "upload",
		"/":                      "upload",
		".hidden":                "hidden",
		"  spaced name.txt ":     "spaced name.txt", //nolint:gocritic // the spaces are the point of this case
		"résumé.pdf":             "résumé.pdf",
		strings.Repeat("a", 300): strings.Repeat("a", 200),
	}
	for in, want := range tests {
		assert.Equal(t, want, SafeName(in), "%q", in)
	}
}

func TestCandidate(t *testing.T) {
	assert.Equal(t, "a.tar.gz", candidate("a.tar.gz", 0))
	assert.Equal(t, "a.tar (1).gz", candidate("a.tar.gz", 1))
	assert.Equal(t, "upload (2)", candidate("upload", 2))
}

func TestNewRefusesSymlinkAndBadOptions(t *testing.T) {
	target := tempFile(t, "t", "x")
	link := filepath.Join(t.TempDir(), "link")
	require.NoError(t, os.Symlink(target, link))
	_, err := New(Options{Path: link, Expire: time.Second})
	assert.ErrorContains(t, err, "symlink")
	_, err = New(Options{Path: target})
	assert.Error(t, err, "no expiry")
	_, err = New(Options{Path: filepath.Join(t.TempDir(), "missing"), Expire: time.Second})
	assert.Error(t, err)
	_, err = New(Options{Receive: true, ReceiveDir: t.TempDir(), Expire: time.Second})
	assert.ErrorContains(t, err, "maximum upload size")
}

const routeTable = `Iface	Destination	Gateway 	Flags	RefCnt	Use	Metric	Mask		MTU	Window	IRTT
wlan0	00000000	0101A8C0	0003	0	0	600	00000000	0	0	0
eth0	00000000	0102A8C0	0003	0	0	100	00000000	0	0	0
eth0	0002A8C0	00000000	0001	0	0	100	00FFFFFF	0	0	0
docker0	00000000	00000000	0000	0	0	0	00000000	0	0	0
`

func TestDefaultRoute(t *testing.T) {
	name, err := DefaultRouteInterface([]byte(routeTable))
	require.NoError(t, err)
	assert.Equal(t, "eth0", name, "lowest metric; a route that is not up is ignored")
	_, err = DefaultRouteInterface([]byte("Iface\tDestination\n"))
	assert.Error(t, err)

	ifaces := []netinfo.RawInterface{
		{Name: "eth0", Addrs: []netip.Prefix{netip.MustParsePrefix("fe80::1/64"), netip.MustParsePrefix("169.254.1.1/16"),
			netip.MustParsePrefix("192.168.2.20/24")}},
	}
	addr, err := LANAddress([]byte(routeTable), ifaces)
	require.NoError(t, err)
	assert.Equal(t, "192.168.2.20", addr.String())
	_, err = LANAddress([]byte(routeTable), nil)
	assert.ErrorContains(t, err, "no IPv4 address")
}

func TestParseBind(t *testing.T) {
	for _, ok := range []string{"127.0.0.1", "192.168.1.5", "::1", "[::1]"} {
		_, err := ParseBind(ok)
		assert.NoError(t, err, ok)
	}
	for _, bad := range []string{"0.0.0.0", "::", "[::]", "::ffff:0.0.0.0", "[::ffff:0.0.0.0]", "localhost", ""} {
		_, err := ParseBind(bad)
		assert.Error(t, err, bad)
	}
}

func TestURL(t *testing.T) {
	assert.Equal(t, "http://192.168.1.5:43121/tok/", URL(&net.TCPAddr{IP: net.ParseIP("192.168.1.5"), Port: 43121}, "tok"))
	assert.Equal(t, "http://[::1]:80/tok/", URL(&net.TCPAddr{IP: net.ParseIP("::1"), Port: 80}, "tok"))
}

// NUL in a name, raw or percent-encoded (RFC 2231): the file lands with
// the NUL removed, or, when Go's header parser rejects the name, the part
// is refused and nothing is written. Either way nothing lands elsewhere.
func TestReceiveNULNames(t *testing.T) {
	tests := []struct {
		disp  string
		code  int
		files []string
	}{
		// Go's header parser rejects a raw NUL: no file name, refused.
		{"form-data; name=\"file\"; filename=\"a\x00b.txt\"", http.StatusBadRequest, nil},
		// Percent-encoded, it decodes to a real NUL, which SafeName drops.
		{"form-data; name=\"file\"; filename*=UTF-8''a%00b.txt", http.StatusOK, []string{"ab.txt"}},
		{"form-data; name=\"file\"; filename*=UTF-8''..%2F..%2Fup.txt", http.StatusOK, []string{"up.txt"}},
	}
	for _, tc := range tests {
		disp := tc.disp
		parent := t.TempDir()
		dir := filepath.Join(parent, "in")
		r := start(t, Options{Receive: true, ReceiveDir: dir, MaxSize: 100})
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		w, err := mw.CreatePart(textproto.MIMEHeader{"Content-Disposition": {disp}})
		require.NoError(t, err)
		_, _ = w.Write([]byte("nul"))
		require.NoError(t, mw.Close())
		resp, err := send(client(), http.MethodPost, r.url, mw.FormDataContentType(), &buf)
		require.NoError(t, err)
		resp.Body.Close()
		assert.Equal(t, tc.code, resp.StatusCode, disp)
		assert.Equal(t, tc.files, dirNames(t, dir), disp)
		assert.Equal(t, []string{"in"}, dirNames(t, parent), disp)
	}
}

func TestZipSkipsHiddenUnlessAll(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "proj")
	for _, p := range []string{"a.txt", ".env", ".git/config", ".ssh/id_ed25519", "sub/.secret", "sub/b.txt"} {
		require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, p), []byte(p), 0o644))
	}
	names := func(all bool) ([]string, Info) {
		r := start(t, Options{Path: dir, All: all})
		resp, err := send(client(), http.MethodGet, r.url, "", nil)
		require.NoError(t, err)
		data, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		require.NoError(t, err)
		var out []string
		for _, f := range zr.File {
			if !strings.HasSuffix(f.Name, "/") {
				out = append(out, f.Name)
			}
		}
		slices.Sort(out)
		return out, r.srv.info
	}
	got, info := names(false)
	assert.Equal(t, []string{"proj/a.txt", "proj/sub/b.txt"}, got)
	assert.Equal(t, 4, info.SkippedHidden, ".env, .git, .ssh, sub/.secret")
	got, info = names(true)
	assert.Len(t, got, 6)
	assert.Zero(t, info.SkippedHidden)
}

func TestShareRootIsRefused(t *testing.T) {
	_, err := New(Options{Path: "/", Expire: time.Second})
	assert.ErrorContains(t, err, "refusing to share /")
}

func TestZipName(t *testing.T) {
	for _, tc := range []struct {
		top, name string
		ok        bool
	}{
		{"proj", "a/b.txt", true},
		{"proj", "../x", false},
		{"/", "etc/passwd", false},
		{"proj", "a/../../x", false},
	} {
		_, ok := zipName(tc.top, tc.name)
		assert.Equal(t, tc.ok, ok, "%s/%s", tc.top, tc.name)
	}
}

func TestReceiveTotalBudgetStopsTheShare(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "in")
	r := start(t, Options{Receive: true, ReceiveDir: dir, MaxSize: 10, MaxTotal: 15})
	code, _ := upload(t, r.url, [][2]string{{"one.bin", "0123456789"}})
	assert.Equal(t, http.StatusOK, code)
	code, body := upload(t, r.url, [][2]string{{"two.bin", "0123456789"}})
	assert.Equal(t, http.StatusRequestEntityTooLarge, code)
	assert.Contains(t, body, "in all")
	assert.Equal(t, ReasonFull, r.wait(t).Reason)
	assert.Equal(t, []string{"one.bin"}, dirNames(t, dir), "no partial or temp file")
}

func TestReceiveFileCountStopsTheShare(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "in")
	r := start(t, Options{Receive: true, ReceiveDir: dir, MaxSize: 10, MaxFiles: 2})
	code, _ := upload(t, r.url, [][2]string{{"a", "1"}, {"b", "2"}, {"c", "3"}})
	assert.Equal(t, http.StatusRequestEntityTooLarge, code)
	sum := r.wait(t)
	assert.Equal(t, ReasonFull, sum.Reason)
	assert.Len(t, sum.Uploads, 2)
	assert.ElementsMatch(t, []string{"a", "b"}, dirNames(t, dir))
}

// An upload still streaming when the share stops leaves nothing behind:
// it was written under a hidden temp name, which Serve removes.
func TestStopRemovesPartialUpload(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "in")
	r := start(t, Options{Receive: true, ReceiveDir: dir, MaxSize: 1 << 20})
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	go func() {
		w, _ := mw.CreateFormFile("file", "slow.bin")
		_, _ = w.Write(bytes.Repeat([]byte("x"), 4096))
		// The body never ends: the client is still sending at the stop.
	}()
	reqDone := make(chan struct{})
	go func() {
		defer close(reqDone)
		resp, err := send(client(), http.MethodPost, r.url, mw.FormDataContentType(), pr)
		if err == nil {
			resp.Body.Close()
		}
	}()
	require.Eventually(t, func() bool {
		names := dirNames(t, dir)
		return len(names) == 1 && strings.HasPrefix(names[0], tempPrefix)
	}, 5*time.Second, 10*time.Millisecond, "the upload is being written to a temp file")
	r.stop()
	assert.Equal(t, ReasonStopped, r.wait(t).Reason)
	assert.Empty(t, dirNames(t, dir), "the temp file is removed")
	_ = pw.Close()
	<-reqDone
}

func TestReceiveDirsGoToTheSudoUser(t *testing.T) {
	var chowned []string
	old := lchown
	lchown = func(p string, _, _ int) error { chowned = append(chowned, p); return nil }
	t.Cleanup(func() { lchown = old })
	base := t.TempDir()
	dir := filepath.Join(base, "Downloads", "tw-share")
	_, err := New(Options{Receive: true, ReceiveDir: dir, MaxSize: 10, Expire: time.Second,
		Owner: &Owner{UID: os.Getuid(), GID: os.Getgid()}})
	require.NoError(t, err)
	assert.Equal(t, []string{filepath.Join(base, "Downloads"), dir}, chowned, "every folder tw created, not only the last")
}

func TestSafeNameDropsFormatCharacters(t *testing.T) {
	assert.Equal(t, "agpj.exe", SafeName("a\u202egpj.exe"))
	assert.Equal(t, "ab.txt", SafeName("a\u200bb.txt"))
}
