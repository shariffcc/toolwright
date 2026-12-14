package share

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"github.com/shariffcc/toolwright/internal/units"
)

// maxNameBytes keeps a name (with a " (999)" suffix) under the 255-byte
// limit of Linux filesystems.
const maxNameBytes = 200

// SafeName reduces a name sent by a browser to a plain file name: the
// last path element (with / or \ as separator), without NUL, control or
// format characters (U+202E would make "a\u202egpj.exe" look like
// "aexe.jpg"), without leading dots or spaces (no hidden files, never "."
// or ".."), at most 200 bytes. An empty result becomes "upload".
func SafeName(raw string) string {
	raw = strings.ReplaceAll(raw, `\`, "/")
	if i := strings.LastIndex(raw, "/"); i >= 0 {
		raw = raw[i+1:]
	}
	var b strings.Builder
	for _, r := range raw {
		if r == utf8.RuneError || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			continue
		}
		b.WriteRune(r)
	}
	name := strings.TrimLeft(strings.TrimSpace(b.String()), ". ")
	for len(name) > maxNameBytes {
		_, size := utf8.DecodeLastRuneInString(name)
		name = name[:len(name)-size]
	}
	if name == "" {
		return "upload"
	}
	return name
}

// candidate is the n-th name tried for a clash: "photo.jpg",
// "photo (1).jpg", "photo (2).jpg"...
func candidate(name string, n int) string {
	if n == 0 {
		return name
	}
	ext := filepath.Ext(name)
	if ext == name { // e.g. "upload" has no extension
		ext = ""
	}
	return fmt.Sprintf("%s (%d)%s", strings.TrimSuffix(name, ext), n, ext)
}

// tempPrefix starts the hidden name an upload is written under until it
// is complete. SafeName drops leading dots, so no upload can be called that.
const tempPrefix = ".tw-share-"

// errBudget means the share's total upload size is used up.
var errBudget = errors.New("total upload size reached")

// publish gives a complete temp file its final name, adding " (n)" until
// the name is free. os.Link never replaces an existing file or symlink
// (it fails with "file exists"), so nothing is ever overwritten. On a
// filesystem without hard links the file is copied into a name created
// with O_EXCL instead.
func publish(root *os.Root, tmp, name string) (string, error) {
	for n := range 1000 {
		c := candidate(name, n)
		err := root.Link(tmp, c)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err == nil {
			return c, root.Remove(tmp)
		}
		ok, err := copyExclusive(root, tmp, c)
		if err != nil {
			return "", err
		}
		if ok {
			return c, root.Remove(tmp)
		}
	}
	return "", fmt.Errorf("no free name for %s", name)
}

// copyExclusive copies tmp to a new file dst; ok is false when dst exists.
func copyExclusive(root *os.Root, tmp, dst string) (ok bool, err error) {
	out, err := root.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	in, err := root.Open(tmp)
	if err == nil {
		_, err = io.Copy(out, in)
		_ = in.Close()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = root.Remove(dst)
		return false, err
	}
	return true, nil
}

// budgetWriter charges every byte written to the share's total budget
// before writing it, so concurrent uploads together stay under MaxTotal.
type budgetWriter struct {
	s       *Server
	f       io.Writer
	charged int64
}

func (b *budgetWriter) Write(p []byte) (int, error) {
	b.s.mu.Lock()
	over := b.s.used+int64(len(p)) > b.s.opts.MaxTotal
	if !over {
		b.s.used += int64(len(p))
		b.charged += int64(len(p))
	}
	b.s.mu.Unlock()
	if over {
		return 0, errBudget
	}
	return b.f.Write(p)
}

// handleReceive shows the upload form (GET) or stores the uploaded files
// (POST). The body is read part by part and streamed to disk, never held
// in memory. A file over MaxSize, or one cut off, is removed and the
// request answered with an error; files completed before it are kept.
func (s *Server) handleReceive(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		s.uploadForm(w, http.StatusOK, "")
		return
	case http.MethodPost:
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	mr, err := r.MultipartReader()
	if err != nil {
		http.Error(w, "expected a multipart/form-data upload", http.StatusBadRequest)
		return
	}
	root, err := os.OpenRoot(s.opts.ReceiveDir)
	if err != nil {
		http.Error(w, "the receive folder is gone", http.StatusInternalServerError)
		return
	}
	defer root.Close()

	var saved []string
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			s.reject(w, r, "", http.StatusBadRequest, "the upload was cut off")
			return
		}
		if part.FormName() == "" || part.FileName() == "" {
			// A plain form field: read and dropped, at most 1 MiB.
			_, _ = io.Copy(io.Discard, io.LimitReader(part, 1<<20))
			continue
		}
		// part.FileName already drops directories (filepath.Base);
		// SafeName also handles backslashes, NUL and leading dots.
		up, status, msg, full := s.saveUpload(r.Context(), root, SafeName(part.FileName()), part)
		if status != 0 {
			s.reject(w, r, up.Name, status, msg)
			if full {
				// The total size or the file count is used up: the share
				// has done all it may, so it stops.
				s.requestStop(ReasonFull)
			}
			return
		}
		up.Path = filepath.Join(s.opts.ReceiveDir, up.Name)
		s.mu.Lock()
		s.summary.Uploads = append(s.summary.Uploads, up)
		s.mu.Unlock()
		saved = append(saved, up.Name)
		s.event(Event{Kind: EventUpload, Name: up.Name, Bytes: up.Bytes, Remote: r.RemoteAddr})
	}
	if len(saved) == 0 {
		s.uploadForm(w, http.StatusBadRequest, "No file was sent.")
		return
	}
	if s.opts.Once {
		s.mu.Lock()
		s.finished = true
		s.mu.Unlock()
	}
	s.uploadForm(w, http.StatusOK, "Received: "+strings.Join(saved, ", "))
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	if s.opts.Once {
		s.requestStop(ReasonOnce)
	}
}

// saveUpload streams one part into a hidden temp file, then gives it its
// final name. A non-zero status means it was refused and nothing of it is
// left on disk; full means the share's total limits are used up.
func (s *Server) saveUpload(ctx context.Context, root *os.Root, name string, src io.Reader) (up Upload, status int, msg string, full bool) {
	up = Upload{Name: name}
	s.mu.Lock()
	if s.files >= s.opts.MaxFiles {
		s.mu.Unlock()
		return up, http.StatusRequestEntityTooLarge, fmt.Sprintf("this share accepts at most %d files", s.opts.MaxFiles), true
	}
	s.files++ // reserved now, so concurrent uploads cannot pass the cap
	s.mu.Unlock()

	f, tmp, err := s.createTemp(root)
	if err != nil {
		s.release(0)
		return up, http.StatusInternalServerError, "could not create " + name, false
	}
	if o := s.opts.Owner; o != nil {
		_ = f.Chown(o.UID, o.GID) // best effort: the file is still received
	}
	bw := &budgetWriter{s: s, f: f}
	// One byte more than allowed tells "exactly at the limit" from "over".
	n, copyErr := io.Copy(bw, ctxReader{ctx: ctx, r: io.LimitReader(src, s.opts.MaxSize+1)})
	closeErr := f.Close()
	up.Bytes = n

	fail := func(status int, msg string, full bool) (Upload, int, string, bool) {
		_ = root.Remove(tmp)
		s.untrack(tmp)
		s.release(bw.charged)
		return up, status, msg, full
	}
	switch {
	case n > s.opts.MaxSize:
		return fail(http.StatusRequestEntityTooLarge, fmt.Sprintf("%s is larger than %s", name, units.FormatSize(s.opts.MaxSize)), false)
	case errors.Is(copyErr, errBudget):
		return fail(http.StatusRequestEntityTooLarge,
			fmt.Sprintf("%s does not fit: this share accepts %s in all", name, units.FormatSize(s.opts.MaxTotal)), true)
	case copyErr != nil || closeErr != nil:
		return fail(http.StatusBadRequest, name+" was cut off", false)
	}
	final, err := publish(root, tmp, name)
	if err != nil {
		return fail(http.StatusInternalServerError, "could not save "+name, false)
	}
	s.untrack(tmp)
	up.Name = final
	return up, 0, "", false
}

// createTemp creates the hidden temp file of one upload (0600, O_EXCL)
// and records it, so Serve can remove it if the upload is cut off.
func (s *Server) createTemp(root *os.Root) (*os.File, string, error) {
	for range 10 {
		suffix, err := randomToken()
		if err != nil {
			return nil, "", err
		}
		tmp := tempPrefix + suffix[:12] + ".part"
		f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return nil, "", err
		}
		s.mu.Lock()
		s.temps[tmp] = true
		s.mu.Unlock()
		return f, tmp, nil
	}
	return nil, "", errors.New("no free temp name")
}

func (s *Server) untrack(tmp string) {
	s.mu.Lock()
	delete(s.temps, tmp)
	s.mu.Unlock()
}

// release gives back a refused upload's file slot and bytes.
func (s *Server) release(bytes int64) {
	s.mu.Lock()
	s.files--
	s.used -= bytes
	s.mu.Unlock()
}

// ctxReader stops reading once ctx ends (expiry, Ctrl-C), so a transfer
// still running then ends and its handler returns.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

func (s *Server) reject(w http.ResponseWriter, r *http.Request, name string, status int, msg string) {
	s.event(Event{Kind: EventRejected, Name: name, Remote: r.RemoteAddr, Err: msg})
	// Closing the connection afterwards spares reading the rest of a
	// large refused body.
	w.Header().Set("Connection", "close")
	s.uploadForm(w, status, msg)
}

func (s *Server) uploadForm(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = uploadPage.Execute(w, pageData{Token: s.token, Message: msg, Max: units.FormatSize(s.opts.MaxSize) + " per file, " + units.FormatSize(s.opts.MaxTotal) + " in all"})
}
