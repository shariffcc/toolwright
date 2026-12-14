package logs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/systemd"
)

// DefaultPoll is how often a followed file is checked for new lines,
// rotation and truncation.
const DefaultPoll = 250 * time.Millisecond

// journalEnv makes journalctl's output the same whatever the user's
// settings (as internal/systemd does).
var journalEnv = []string{"LC_ALL=C", "SYSTEMD_COLORS=0", "SYSTEMD_PAGER=", "SYSTEMD_LESS="}

// Output receives what Follow produces. Both are called from one goroutine
// only, so they need no locking.
type Output struct {
	Entry func(Entry)
	Warn  func(string)
}

// Follow prints the last lines like Run, then every new line as it is
// written, until ctx is cancelled (Ctrl-C), which is a clean stop (nil).
// A source that cannot be read stops it before anything is followed.
func Follow(ctx context.Context, d Deps, srcs []Source, opts Options, out Output) error {
	rep, results, warnings, err := collect(ctx, d, srcs, opts)
	if err != nil {
		return err
	}
	for _, w := range warnings {
		out.Warn(w)
	}
	for _, e := range rep.Entries {
		out.Entry(e)
	}

	// Each source runs in its own goroutine and sends what it reads on
	// one channel; only this goroutine calls out, so lines never mix.
	type msg struct {
		entry Entry
		warn  string
	}
	ch := make(chan msg)
	send := func(m msg) bool {
		select {
		case ch <- m:
			return true
		case <-ctx.Done():
			return false
		}
	}
	var wg sync.WaitGroup
	for i, s := range rep.Sources {
		if s.Error != "" {
			continue // skipped (no systemd): already warned
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			emit := func(e Entry) bool { return send(msg{entry: e}) }
			var err error
			if s.Kind == KindUnit {
				err = followUnit(ctx, d, s, opts, results[i].lastAt, emit)
			} else {
				err = followFile(ctx, d, s, opts, results[i].size, emit)
			}
			if err != nil && ctx.Err() == nil {
				send(msg{warn: fmt.Sprintf("%s: stopped following: %v", s.Name, err)})
			}
		}()
	}
	// Close the channel once every source has ended, so the loop below
	// ends too when nothing is left to follow.
	go func() { wg.Wait(); close(ch) }()
	for {
		select {
		case <-ctx.Done():
			// Wait for the sources to stop (each one watches ctx too), so
			// no goroutine or journalctl outlives Follow.
			for range ch {
			}
			return nil
		case m, ok := <-ch:
			if !ok {
				return nil
			}
			if m.warn != "" {
				out.Warn(m.warn)
			} else {
				out.Entry(m.entry)
			}
		}
	}
}

// followUnit streams `journalctl -f -o json` for a unit, from just after
// the newest entry already shown (after, zero when there was none).
func followUnit(ctx context.Context, d Deps, s Source, opts Options, after time.Time, emit func(Entry) bool) error {
	if d.Stream == nil {
		return errors.New("following units is not supported here")
	}
	if err := d.Journal.Available("journalctl"); err != nil {
		return err
	}
	q := unitQuery(d, s, opts)
	args := []string{"--no-pager", "--quiet", "--output=json", "--follow"}
	if after.IsZero() {
		args = append(args, "--lines=0") // only new entries
	} else {
		// Everything since the second of the last entry shown; entries
		// up to that entry itself are dropped below. --lines lifts -f's
		// default of 10.
		args = append(args, "--since=@"+strconv.FormatInt(after.Unix(), 10), "--lines=1000")
	}
	args = append(args, journalArgs(q)...)
	var stopErr error
	err := d.Stream(ctx, platform.Cmd{Name: "journalctl", Args: args, Env: journalEnv}, func(line []byte) {
		if stopErr != nil {
			return
		}
		for _, je := range systemd.ParseJournalJSON(line) {
			if !after.IsZero() && !je.Time.After(after) {
				continue
			}
			if opts.Grep != nil && !opts.Grep.MatchString(je.Message) {
				continue
			}
			if !emit(journalEntry(s.Name, je)) {
				stopErr = ctx.Err()
			}
		}
	})
	if err == nil {
		err = errors.New("journalctl ended")
	}
	return err
}

// journalArgs turns a query's unit selection and priority into arguments,
// the way systemd.Client.Journal does.
func journalArgs(q systemd.JournalQuery) []string {
	var args []string
	for _, u := range q.Units {
		args = append(args, "--unit="+u)
	}
	for _, u := range q.UserUnits {
		args = append(args, "--user-unit="+u)
	}
	if q.Priority != "" {
		args = append(args, "--priority="+q.Priority)
	}
	if len(q.Matches) > 0 {
		args = append(append(args, "--"), q.Matches...)
	}
	return args
}

// followFile follows a file by name, like tail -F, from offset: when the
// file is rotated (a new file at the path), the rest of the old one is
// read, then the new one from its start; when it is truncated (smaller
// than what was read), it is read again from its start.
func followFile(ctx context.Context, d Deps, s Source, opts Options, offset int64, emit func(Entry) bool) error {
	poll := d.Poll
	if poll <= 0 {
		poll = DefaultPoll
	}
	f, err := OpenLog(s.Path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }() // f changes on rotation: close the last one
	var partial []byte               // a line written without its "\n" yet

	// flush emits the complete lines in data and keeps the rest.
	flush := func(data []byte, final bool) bool {
		partial = append(partial, data...)
		for {
			i := bytes.IndexByte(partial, '\n')
			if i < 0 {
				break
			}
			if !emitLine(d, s, opts, partial[:i], emit) {
				return false
			}
			partial = partial[i+1:]
		}
		if final && len(partial) > 0 {
			ok := emitLine(d, s, opts, partial, emit)
			partial = nil
			return ok
		}
		if len(partial) > maxLine {
			partial = partial[len(partial)-maxLine:]
		}
		return true
	}
	// readNew reads what was appended since offset.
	readNew := func() (bool, error) {
		fi, err := f.Stat()
		if err != nil {
			return true, err
		}
		if fi.Size() < offset {
			offset, partial = 0, nil // truncated: start over
		}
		// In chunks: a file that grew by gigabytes between two polls
		// must not be read into memory at once.
		buf := make([]byte, tailChunk)
		for offset < fi.Size() {
			n, err := f.ReadAt(buf[:min(int64(len(buf)), fi.Size()-offset)], offset)
			if n == 0 || (err != nil && !errors.Is(err, io.EOF)) {
				return true, err
			}
			offset += int64(n)
			if !flush(buf[:n], false) {
				return false, nil
			}
		}
		return true, nil
	}

	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		if ok, err := readNew(); err != nil || !ok {
			return err
		}
		// Rotated: the path now names another file (or none yet).
		cur, err := os.Stat(s.Path)
		if err != nil {
			continue // moved away and not recreated yet: keep the old one
		}
		old, err := f.Stat()
		if err != nil || os.SameFile(cur, old) {
			continue
		}
		if ok, err := readNew(); err != nil || !ok { // the old file's last lines
			return err
		}
		if !flush(nil, true) {
			return nil
		}
		nf, err := OpenLog(s.Path) // never blocks on a FIFO put at the path
		if err != nil {
			continue // replaced by something we cannot open: try again
		}
		_ = f.Close()
		f, offset = nf, 0
	}
}

// emitLine filters one followed line and sends it on.
func emitLine(d Deps, s Source, opts Options, b []byte, emit func(Entry) bool) bool {
	line := string(bytes.TrimSuffix(b, []byte("\r")))
	if line == "" || !matches(line, opts) {
		return true
	}
	return emit(fileEntry(s.Name, line, d.now(), d.loc()))
}
