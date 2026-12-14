package share

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path"
	"strings"
	"syscall"
)

// handleSend sends the file, or the folder as a zip. A transfer counts as
// complete only when every byte was written; then Once stops the share.
func (s *Server) handleSend(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var n int64
	var err error
	if s.info.Dir {
		n, err = s.sendZip(w, r)
	} else {
		n, err = s.sendFile(w, r)
	}
	if err != nil || r.Method == http.MethodHead {
		return // the client went away, or only asked for headers
	}
	// Push the last bytes out before Once lets Serve shut down.
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	s.mu.Lock()
	s.summary.Downloads++
	if s.opts.Once {
		s.finished = true
	}
	s.mu.Unlock()
	s.event(Event{Kind: EventDownload, Name: s.info.Name, Bytes: n, Remote: r.RemoteAddr})
	if s.opts.Once {
		s.requestStop(ReasonOnce)
	}
}

func attachment(name string) string {
	if v := mime.FormatMediaType("attachment", map[string]string{"filename": name}); v != "" {
		return v
	}
	return "attachment"
}

// openRegular opens name for reading only if it is (still) the regular
// file lstat saw: a file swapped for a symlink or a FIFO in between is
// refused. O_NONBLOCK keeps a FIFO from blocking the open forever.
func openRegular(open func(flag int) (*os.File, error), lstat func() (fs.FileInfo, error)) (*os.File, fs.FileInfo, error) {
	before, err := lstat()
	if err != nil {
		return nil, nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("%s is not a regular file", before.Name())
	}
	f, err := open(os.O_RDONLY | syscall.O_NOFOLLOW | syscall.O_NONBLOCK)
	if err != nil {
		return nil, nil, err
	}
	after, err := f.Stat()
	if err != nil || !after.Mode().IsRegular() || !os.SameFile(before, after) {
		_ = f.Close()
		return nil, nil, fmt.Errorf("%s changed while opening it", before.Name())
	}
	return f, after, nil
}

func (s *Server) sendFile(w http.ResponseWriter, r *http.Request) (int64, error) {
	p := s.opts.Path
	f, fi, err := openRegular(
		func(flag int) (*os.File, error) { return os.OpenFile(p, flag, 0) },
		func() (fs.FileInfo, error) { return os.Lstat(p) },
	)
	if err != nil {
		http.Error(w, "the shared file is gone or changed", http.StatusGone)
		return 0, err
	}
	defer f.Close()
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", attachment(s.info.Name))
	h.Set("Content-Length", fmt.Sprint(fi.Size()))
	if r.Method == http.MethodHead {
		return 0, nil
	}
	// No http.ServeContent: it answers Range requests, and a partial
	// download must not count as the one complete transfer of --once.
	n, err := io.CopyN(w, ctxReader{ctx: r.Context(), r: f}, fi.Size())
	return n, err
}

// sendZip streams the folder as a zip, straight to the client (no temp
// file). The walk goes through an os.Root, so nothing outside the folder
// is reachable; symlinks (to files or folders, inside or outside) are
// skipped, and so are FIFOs, sockets and devices. Hidden entries (.env,
// .git, .ssh...) are skipped too unless All is set.
func (s *Server) sendZip(w http.ResponseWriter, r *http.Request) (int64, error) {
	root, err := os.OpenRoot(s.opts.Path)
	if err != nil {
		http.Error(w, "the shared folder is gone", http.StatusGone)
		return 0, err
	}
	defer root.Close()
	h := w.Header()
	h.Set("Content-Type", "application/zip")
	h.Set("Content-Disposition", attachment(s.info.Name))
	if r.Method == http.MethodHead {
		return 0, nil
	}

	cw := &countingWriter{w: w}
	zw := zip.NewWriter(cw)
	top := path.Base(s.opts.Path) // entries unpack into one folder
	walkErr := fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			if d != nil && d.IsDir() && name != "." {
				return fs.SkipDir // an unreadable subfolder is left out
			}
			return nil
		}
		if name == "." {
			return nil
		}
		if hidden(d.Name()) && !s.opts.All {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		entry, ok := zipName(top, name)
		if !ok {
			return nil
		}
		// WalkDir reports a symlink as a symlink and never descends into
		// one; skipping it here keeps its target out of the zip too.
		switch t := d.Type(); {
		case t&fs.ModeSymlink != 0:
			return nil
		case d.IsDir():
			_, err := zw.CreateHeader(&zip.FileHeader{Name: entry + "/", Method: zip.Store})
			return err
		case !t.IsRegular():
			return nil
		}
		return addZipFile(r.Context(), zw, root, entry, name)
	})
	if walkErr != nil {
		return cw.n, walkErr
	}
	if err := zw.Close(); err != nil {
		return cw.n, err
	}
	return cw.n, nil
}

// errClient marks a failed write to the client: the zip cannot go on.
var errClient = errors.New("client write failed")

// zipName is the entry name for name (a path relative to the folder):
// "top/name". It is never absolute and never holds ".." (fs.ValidPath),
// so unpacking it cannot write outside the folder it creates.
func zipName(top, name string) (string, bool) {
	entry := top + "/" + name
	return entry, fs.ValidPath(entry) && !strings.HasPrefix(entry, "/")
}

func addZipFile(ctx context.Context, zw *zip.Writer, root *os.Root, entry, name string) error {
	f, fi, err := openRegular(
		func(flag int) (*os.File, error) { return root.OpenFile(name, flag, 0) },
		func() (fs.FileInfo, error) { return root.Lstat(name) },
	)
	if err != nil {
		return nil // unreadable or changed: left out
	}
	defer f.Close()
	hdr, err := zip.FileInfoHeader(fi)
	if err != nil {
		return nil
	}
	hdr.Name, hdr.Method = entry, zip.Deflate
	out, err := zw.CreateHeader(hdr)
	if err != nil {
		return errors.Join(errClient, err)
	}
	if _, err := io.Copy(out, ctxReader{ctx: ctx, r: f}); err != nil {
		return errors.Join(errClient, err)
	}
	return nil
}

type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}
