package logs

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
)

// tailChunk is how much of a file is read at a time, from the end.
const tailChunk = 64 << 10

// maxLine caps one line: a file without newlines (a binary file, a huge
// JSON blob) cannot make tw hold all of it in memory.
const maxLine = 1 << 20

// verdict says what tailLines should do with a line.
type verdict int

const (
	skip verdict = iota // not wanted, keep looking
	keep                // wanted
	stop                // not wanted, and nothing before it is (older than --since)
)

// tailLines returns up to n lines that judge keeps, from the part of r
// before end, oldest first. It reads backwards in chunks, so the last lines
// of a multi-gigabyte log cost as much as those of a small one. Empty lines
// are skipped and a trailing "\r" is removed.
//
// maxScan (0 = no limit) caps the bytes read from the end: a --grep that
// matches nothing in a huge file would otherwise read all of it. limited
// reports that the cap stopped the search. Cancelling ctx (Ctrl-C, the MCP
// deadline) stops it between two chunks.
func tailLines(ctx context.Context, r io.ReaderAt, end int64, n int, maxScan int64, judge func(string) verdict) (lines []string, limited bool, err error) {
	floor := int64(0) // nothing before this offset is read
	if maxScan > 0 && end > maxScan {
		floor = end - maxScan
	}
	// lines is filled newest first and reversed at the end.
	pos := end
	var partial []byte // the start of data read so far: a line that may begin earlier
	done := false
	// take judges one line; it reports whether to stop reading.
	take := func(b []byte) bool {
		line := strings.TrimSuffix(string(b), "\r")
		if line == "" {
			return false
		}
		switch judge(line) {
		case keep:
			lines = append(lines, line)
			return len(lines) >= n
		case stop:
			return true
		}
		return false
	}
	for pos > floor && !done {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		size := min(int64(tailChunk), pos-floor)
		pos -= size
		buf := make([]byte, size, int(size)+len(partial))
		if _, err := r.ReadAt(buf, pos); err != nil && !errors.Is(err, io.EOF) {
			return nil, false, err
		}
		buf = append(buf, partial...) // fits: buf was made with room for it
		data := buf
		// Every '\n' ends a line; what follows the last one in data is a
		// complete line (or the unterminated end of the file).
		for !done {
			i := bytes.LastIndexByte(data, '\n')
			if i < 0 {
				break
			}
			done = take(data[i+1:])
			data = data[:i]
		}
		if len(data) > maxLine {
			data = data[len(data)-maxLine:]
		}
		partial = data
	}
	switch {
	case done:
	case floor > 0:
		// Stopped by maxScan: partial may be the cut end of a longer line.
		limited = true
	case len(partial) > 0:
		take(partial) // the file's first line
	}
	slices.Reverse(lines)
	return lines, limited, nil
}
