package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/output"
	"github.com/shariffcc/toolwright/internal/testutil"
	"github.com/shariffcc/toolwright/internal/tools/share"
)

// shareBuffer is a bytes.Buffer safe to read while tw writes to it from
// another goroutine.
type shareBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *shareBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *shareBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// shareRunning is `tw share ...` running in the background on loopback.
type shareRunning struct {
	out    *shareBuffer
	errOut *shareBuffer
	code   chan int
	cancel context.CancelFunc
	info   share.Info
}

// shareStart runs tw share with --json and waits for its envelope.
func shareStart(t *testing.T, args ...string) *shareRunning {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	r := &shareRunning{out: &shareBuffer{}, errOut: &shareBuffer{}, code: make(chan int, 1), cancel: cancel}
	go func() {
		r.code <- Execute(ctx, append([]string{"share", "--json"}, args...), strings.NewReader(""), r.out, r.errOut)
	}()

	deadline := time.Now().Add(5 * time.Second)
	for !strings.HasSuffix(r.out.String(), "}\n") {
		select {
		case code := <-r.code:
			t.Fatalf("tw share exited with %d before serving: %s %s", code, r.out.String(), r.errOut.String())
		default:
		}
		require.True(t, time.Now().Before(deadline), "no envelope: %s", r.errOut.String())
		time.Sleep(5 * time.Millisecond)
	}
	var env struct {
		OK   bool       `json:"ok"`
		Data share.Info `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(r.out.String()), &env))
	require.True(t, env.OK)
	r.info = env.Data
	return r
}

// shareSend makes one request with a context (the noctx linter wants one).
func shareSend(method, u, contentType string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(context.Background(), method, u, body)
	if err != nil {
		return nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	return http.DefaultClient.Do(req)
}

func (r *shareRunning) wait(t *testing.T) int {
	t.Helper()
	select {
	case code := <-r.code:
		return code
	case <-time.After(5 * time.Second):
		t.Fatal("tw share did not stop")
		return -1
	}
}

func TestShareFileOnceJSON(t *testing.T) {
	isolate(t)
	file := filepath.Join(t.TempDir(), "notes.txt")
	require.NoError(t, os.WriteFile(file, []byte("hello from tw"), 0o644))

	r := shareStart(t, file, "--bind", "127.0.0.1", "--once", "--expire", "30s")
	assert.True(t, strings.HasPrefix(r.info.URL, "http://127.0.0.1:"), r.info.URL)
	assert.Equal(t, "notes.txt", r.info.Name)
	assert.Equal(t, int64(13), r.info.Size)
	assert.True(t, r.info.Once)
	assert.WithinDuration(t, time.Now().Add(30*time.Second), r.info.ExpiresAt, 5*time.Second)

	// Without the token: 404.
	base := strings.TrimSuffix(r.info.URL, "/")
	base = base[:strings.LastIndex(base, "/")]
	resp, err := shareSend(http.MethodGet, base+"/notes.txt", "", nil)
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, http.StatusNotFound, resp.StatusCode)

	resp, err = shareSend(http.MethodGet, r.info.URL, "", nil)
	require.NoError(t, err)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	assert.Equal(t, "hello from tw", string(body))

	assert.Equal(t, apperr.ExitOK, r.wait(t))
	assert.Equal(t, 1, strings.Count(r.out.String(), `"tool": "share"`), "exactly one envelope")
}

func TestShareReceiveCLI(t *testing.T) {
	isolate(t)
	dir := filepath.Join(t.TempDir(), "inbox")
	r := shareStart(t, "--receive", dir, "--bind", "127.0.0.1", "--once", "--max-size", "1K", "--expire", "30s")
	assert.Equal(t, share.ModeReceive, r.info.Mode)
	assert.Equal(t, int64(1024), r.info.MaxSize)

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	w, err := mw.CreateFormFile("file", "../../up.txt")
	require.NoError(t, err)
	_, _ = w.Write([]byte("uploaded"))
	require.NoError(t, mw.Close())
	resp, err := shareSend(http.MethodPost, r.info.URL, mw.FormDataContentType(), &buf)
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)

	assert.Equal(t, apperr.ExitOK, r.wait(t))
	got, err := os.ReadFile(filepath.Join(dir, "up.txt"))
	require.NoError(t, err)
	assert.Equal(t, "uploaded", string(got))
}

func TestShareCtrlCAndExpiry(t *testing.T) {
	isolate(t)
	file := filepath.Join(t.TempDir(), "f")
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o644))

	r := shareStart(t, file, "--bind", "127.0.0.1")
	r.cancel() // what Ctrl-C does through signal.NotifyContext
	assert.Equal(t, apperr.ExitOK, r.wait(t))

	r = shareStart(t, file, "--bind", "127.0.0.1", "--expire", "200ms")
	assert.Equal(t, apperr.ExitOK, r.wait(t))
	resp, err := shareSend(http.MethodGet, r.info.URL, "", nil)
	if err == nil {
		resp.Body.Close()
	}
	assert.Error(t, err, "nothing listens after expiry")
}

func TestShareUsageErrors(t *testing.T) {
	isolate(t)
	file := filepath.Join(t.TempDir(), "f")
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o644))
	tests := []struct {
		args []string
		code int
	}{
		{[]string{"share", "--bind", "127.0.0.1"}, apperr.ExitUsage},
		{[]string{"share", file, "--bind", "0.0.0.0"}, apperr.ExitUsage},
		{[]string{"share", file, "--bind", "::"}, apperr.ExitUsage},
		{[]string{"share", file, "--bind", "127.0.0.1", "--max-size", "1M"}, apperr.ExitUsage},
		{[]string{"share", file, "--bind", "127.0.0.1", "--expire", "soon"}, apperr.ExitUsage},
		{[]string{"share", file, "--bind", "127.0.0.1", "--expire", "0s"}, apperr.ExitUsage},
		{[]string{"share", filepath.Join(t.TempDir(), "missing"), "--bind", "127.0.0.1"}, apperr.ExitError},
		{[]string{"share", "a", "b"}, apperr.ExitUsage},
		{[]string{"share", file, "--bind", "127.0.0.1", "--max-total", "1G"}, apperr.ExitUsage},
		{[]string{"share", "--receive", "--bind", "127.0.0.1", "--max-size", "2M", "--max-total", "1M"}, apperr.ExitUsage},
		{[]string{"share", "--receive", "--bind", "127.0.0.1", "--all"}, apperr.ExitUsage},
		{[]string{"share", "/", "--bind", "127.0.0.1"}, apperr.ExitUsage},
		{[]string{"share", file, "--bind", "::ffff:0.0.0.0"}, apperr.ExitUsage},
	}
	for _, tc := range tests {
		code, _, stderr := run(t, tc.args...)
		assert.Equal(t, tc.code, code, "%v: %s", tc.args, stderr)
	}
}

func TestShareDryRunServesNothing(t *testing.T) {
	isolate(t)
	dir := filepath.Join(t.TempDir(), "inbox")
	code, out, _ := run(t, "share", "--receive", dir, "--bind", "127.0.0.1", "--dry-run", "--json")
	require.Equal(t, apperr.ExitOK, code, out)
	assert.Contains(t, out, `"dry_run": true`)
	_, err := os.Stat(dir)
	assert.True(t, os.IsNotExist(err), "the receive folder is not even created")
}

func TestRenderShareGolden(t *testing.T) {
	info := share.Info{
		URL: "http://192.168.1.5:43121/k5ufq3s2xw7c4mjnrphv6ebtla/", Mode: share.ModeSend,
		Path: "/home/you/report.pdf", Name: "report.pdf", Size: 482_133, PIN: "042917",
		ExpiresAt: time.Date(2026, 12, 14, 9, 10, 0, 0, time.UTC), Once: true,
	}
	code, err := shareQR(info.URL)
	require.NoError(t, err)
	r, buf := plainRenderer()
	renderShareReady(r, info, code, time.UTC)
	r.Blank()
	renderShareReady(r, share.Info{
		URL: "http://192.168.1.5:40001/qwertyuiopasdfghjklzxcvbnm/", Mode: share.ModeReceive, Path: "/home/you/Downloads/tw-share",
		Dir: true, ExpiresAt: time.Date(2026, 12, 14, 9, 10, 0, 0, time.UTC), MaxSize: 2 << 30, MaxTotal: 20 << 30,
	}, "", time.UTC)
	r.Blank()
	renderShareReady(r, share.Info{
		URL: "http://192.168.1.5:40002/zxcvbnmasdfghjklqwertyuiop/", Mode: share.ModeSend, Path: "/home/you/project",
		Name: "project.zip", Dir: true, ExpiresAt: time.Date(2026, 12, 14, 9, 10, 0, 0, time.UTC), SkippedHidden: 3,
	}, "", time.UTC)
	testutil.Golden(t, "share_plain", buf.Bytes())

	var js bytes.Buffer
	require.NoError(t, output.WriteJSON(&js, output.NewEnvelope("share", "dev", info, nil, nil)))
	testutil.Golden(t, "share_json", js.Bytes())
}

func TestShareQRShape(t *testing.T) {
	code, err := shareQR("http://127.0.0.1:1/x/")
	require.NoError(t, err)
	lines := strings.Split(strings.TrimRight(code, "\n"), "\n")
	width := len([]rune(lines[0]))
	for _, l := range lines {
		assert.Len(t, []rune(l), width)
	}
	// Two modules per line: about half as many lines as columns.
	assert.InDelta(t, width/2, len(lines), 1)
}
