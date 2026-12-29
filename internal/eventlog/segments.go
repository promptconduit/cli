package eventlog

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/promptconduit/cli/internal/filelock"
)

// Segments: the event log is the live file (events.jsonl) plus closed segments
// beside it, events-<closed at, UTC>.jsonl. When the live file reaches
// SegmentBytes the next capture renames it to a segment and starts a new one.
//
//   - A rename moves no bytes, so nothing can be lost. It waits for hooks that
//     are mid-append (see lock.go), so a closed segment doesn't change.
//   - The name says when the segment was closed. Records are captured before
//     they are appended, so none in it is newer: a reader that needs records
//     since T skips every segment closed before T, and retention deletes a
//     segment closed before the window as a whole file, with no rewrite.
//   - A log from before segments becomes one large first segment. It is not
//     split; the pruner rewrites it as its records expire, as it did before.
//
// Read the log through Open, Files, Tail, TailBytes, Resume or Follow, never by opening
// EventsJSONLPath directly: it is only the newest part.

// SegmentBytes is the size at which the live file is closed. Only tests change it.
var SegmentBytes int64 = 64 * 1024 * 1024

const (
	segmentPrefix = "events-"
	segmentSuffix = ".jsonl"
	segmentLayout = "20060102T150405.000Z"

	// segmentSlack covers small clock steps, and a line appended without the
	// lock just after the segment was named.
	segmentSlack = time.Hour

	// closeLockWait is how long a capture waits for other appenders before it
	// leaves closing the file to a later one.
	closeLockWait = 250 * time.Millisecond
)

type segment struct {
	path   string
	closed time.Time
}

// segmentsOf lists the closed segments beside the live log at livePath, oldest
// first.
func segmentsOf(livePath string) ([]segment, error) {
	dir := filepath.Dir(livePath)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var segs []segment
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, segmentPrefix) || !strings.HasSuffix(name, segmentSuffix) {
			continue
		}
		stamp := strings.TrimSuffix(strings.TrimPrefix(name, segmentPrefix), segmentSuffix)
		t, err := time.Parse(segmentLayout, stamp)
		if err != nil {
			continue // someone else's file
		}
		segs = append(segs, segment{filepath.Join(dir, name), t})
	}
	sort.Slice(segs, func(i, j int) bool { return segs[i].path < segs[j].path })
	return segs, nil
}

// closedBefore reports whether every record in the segment is older than t.
func (s segment) closedBefore(t time.Time) bool { return s.closed.Add(segmentSlack).Before(t) }

// closeFullSegment renames the live log to a segment once it has reached
// SegmentBytes. It costs one stat when it hasn't. It takes the prune lock
// without waiting, so it never moves the file under a prune or rewrite, and then
// the exclusive append lock. When either is busy, or the rename fails, a later
// capture tries again.
func closeFullSegment(livePath string) {
	full := func() bool {
		info, err := os.Stat(livePath)
		return err == nil && info.Size() >= SegmentBytes
	}
	if !full() {
		return
	}
	release, ok := tryPruneLock()
	if !ok {
		return
	}
	defer release()
	unlock, ok := filelock.Exclusive(appendLockPath(livePath), closeLockWait)
	if !ok {
		return
	}
	defer unlock()
	if !full() {
		return // another hook closed it first
	}
	name := segmentPrefix + nowUTC().Format(segmentLayout) + segmentSuffix
	target := filepath.Join(filepath.Dir(livePath), name)
	if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
		return
	}
	_ = os.Rename(livePath, target)
}

// Files returns the files of the log at livePath that can hold records
// captured at or after since (zero: all), oldest first. The live file is last;
// it is left out when it doesn't exist.
func Files(livePath string, since time.Time) ([]string, error) {
	files, _, err := openFiles(livePath, notBefore(since))
	if err != nil {
		return nil, err
	}
	paths := make([]string, 0, len(files))
	for _, f := range files {
		paths = append(paths, f.path)
	}
	closeAll(files)
	return paths, nil
}

type openFile struct {
	*os.File
	path string
	size int64
	live bool
}

func closeAll(files []openFile) {
	for _, f := range files {
		_ = f.Close()
	}
}

func notBefore(since time.Time) func(segment) bool {
	return func(s segment) bool { return !s.closedBefore(since) }
}

func allSegments(segment) bool { return true }

// openFiles opens a consistent set of the log's files, oldest first: the
// segments keep accepts, and the live file. newest is the name of the last
// segment closed before the live file ("" for none), kept or not.
//
// The live file is opened before the segments are listed: if a hook closes it
// in between, it is in the list too and is dropped there as the same file, so no
// record is missed or read twice.
func openFiles(livePath string, keep func(segment) bool) (files []openFile, newest string, err error) {
	live, err := os.Open(livePath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, "", err
	}
	defer func() {
		if err != nil {
			closeAll(files)
			files = nil
			if live != nil {
				_ = live.Close()
			}
		}
	}()
	var liveInfo os.FileInfo
	if live != nil {
		if liveInfo, err = live.Stat(); err != nil {
			return files, "", err
		}
	}
	segs, err := segmentsOf(livePath)
	if err != nil {
		return files, "", err
	}
	for i, s := range segs {
		// Only the newest segment can be the live file we just opened.
		if i == len(segs)-1 && live != nil {
			if info, statErr := os.Stat(s.path); statErr == nil && os.SameFile(info, liveInfo) {
				break
			}
		}
		newest = filepath.Base(s.path)
		if !keep(s) {
			continue
		}
		f, openErr := os.Open(s.path)
		if errors.Is(openErr, os.ErrNotExist) {
			continue // expired and pruned since the listing
		}
		if openErr != nil {
			return files, "", openErr
		}
		info, statErr := f.Stat()
		if statErr != nil {
			_ = f.Close()
			return files, "", statErr
		}
		files = append(files, openFile{f, s.path, info.Size(), false})
	}
	if live != nil {
		files = append(files, openFile{live, livePath, liveInfo.Size(), true})
	}
	return files, newest, nil
}

// Open returns one stream over the records of the log at livePath, oldest
// first, skipping segments that only hold records from before since (zero:
// none). It is a file-level filter: older records can still come through. The
// error is os.ErrNotExist when there is no log.
func Open(livePath string, since time.Time) (io.ReadCloser, error) {
	files, _, err := openFiles(livePath, notBefore(since))
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, &os.PathError{Op: "open", Path: livePath, Err: os.ErrNotExist}
	}
	return newChain(files), nil
}

// chain reads files one after the other. A segment that ends mid-line (a write
// cut short) gets a newline, so its last record can't run into the next file's
// first.
type chain struct {
	io.Reader
	files []openFile
}

func (c *chain) Close() error {
	closeAll(c.files)
	return nil
}

func newChain(files []openFile) *chain {
	rs := make([]io.Reader, 0, len(files))
	for i, f := range files {
		rs = append(rs, f)
		if i < len(files)-1 && !endsWithNewline(f) {
			rs = append(rs, strings.NewReader("\n"))
		}
	}
	return &chain{io.MultiReader(rs...), files}
}

func endsWithNewline(f openFile) bool {
	if f.size == 0 {
		return true
	}
	b := make([]byte, 1)
	_, err := f.ReadAt(b, f.size-1)
	return err != nil || b[0] == '\n'
}

// Position is how far an incremental reader has read: Offset bytes into the
// file that was live when Segment was the newest closed segment ("" for none).
// When the live file is closed it becomes the first segment after Segment, so
// the reader goes on in it at the same offset.
type Position struct {
	Segment string `json:"segment,omitempty"`
	Offset  int64  `json:"offset"`
}

// Resumed is a log opened at a Position.
type Resumed struct {
	// Reset means the position no longer fits (the file was rewritten and is
	// shorter): reading starts over, so what was counted before must be dropped.
	Reset bool

	files []openFile
	pos   Position
}

// Resume opens the log at livePath where pos left off. A zero position, or one
// that no longer fits, starts at the first file that can hold records from
// since on. The error is os.ErrNotExist when there is no log.
func Resume(livePath string, pos Position, since time.Time) (*Resumed, error) {
	reset := false
	if pos != (Position{}) {
		rest, _, err := openFiles(livePath, func(s segment) bool { return filepath.Base(s.path) > pos.Segment })
		if err != nil {
			return nil, err
		}
		if len(rest) > 0 && rest[0].size >= pos.Offset {
			if _, err := rest[0].Seek(pos.Offset, io.SeekStart); err != nil {
				closeAll(rest)
				return nil, err
			}
			return &Resumed{files: rest, pos: pos}, nil
		}
		closeAll(rest)
		if len(rest) == 0 && pos.Offset == 0 {
			return &Resumed{pos: pos}, nil // all read; no live file yet
		}
		reset = true
	}
	files, newest, err := openFiles(livePath, notBefore(since))
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, &os.PathError{Op: "open", Path: livePath, Err: os.ErrNotExist}
	}
	r := &Resumed{Reset: reset, files: files}
	if files[0].live {
		r.pos.Segment = newest // older segments are skipped for good
	}
	return r, nil
}

// Lines calls fn with every complete record (with its newline) after the
// position. A partial last line, a hook mid-write, is left for next time.
func (r *Resumed) Lines(fn func(line []byte)) error {
	for _, f := range r.files {
		br := bufio.NewReaderSize(f, 256<<10)
		for {
			line, err := br.ReadBytes('\n')
			if n := len(line); n > 0 && line[n-1] == '\n' {
				r.pos.Offset += int64(n)
				fn(line)
			}
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return err
			}
		}
		if !f.live {
			r.pos = Position{Segment: filepath.Base(f.path)}
		}
	}
	return nil
}

// Position is where the next Resume should start.
func (r *Resumed) Position() Position { return r.pos }

// Close closes the log.
func (r *Resumed) Close() { closeAll(r.files) }

// TailBytes returns the newest maxBytes of the log at livePath (whole when it
// is smaller), across segments. Started mid-line, partial is true and the
// first line is incomplete. No log: nil.
func TailBytes(livePath string, maxBytes int64) (data []byte, partial bool, err error) {
	files, _, err := openFiles(livePath, allSegments)
	if err != nil {
		return nil, false, err
	}
	defer closeAll(files)
	var parts [][]byte // newest first
	left := maxBytes
	for i := len(files) - 1; i >= 0; i-- {
		f := files[i]
		if f.size == 0 {
			continue
		}
		if left <= 0 {
			break // stopped exactly at a file boundary: the first line is whole
		}
		n := min(left, f.size)
		buf := make([]byte, n)
		got, err := f.ReadAt(buf, f.size-n)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, false, err
		}
		buf = buf[:got]
		if i < len(files)-1 && got > 0 && buf[got-1] != '\n' {
			buf = append(buf, '\n')
		}
		parts = append(parts, buf)
		left -= n
		partial = n < f.size
	}
	for i := len(parts) - 1; i >= 0; i-- {
		data = append(data, parts[i]...)
	}
	return data, partial, nil
}

// Tail returns up to maxLines records from the end of the log at livePath
// (maxLines <= 0: all) and the position after them, for Resume. A partial last
// line, a hook mid-write, is left out. No log: "".
func Tail(livePath string, maxLines int) (string, Position, error) {
	files, newest, err := openFiles(livePath, allSegments)
	if err != nil {
		return "", Position{}, err
	}
	defer closeAll(files)
	pos := Position{Segment: newest}
	out, need := "", maxLines
	for i := len(files) - 1; i >= 0 && (maxLines <= 0 || need > 0); i-- {
		f := files[i]
		if f.live {
			if f.size, err = wholeLines(f, f.size); err != nil {
				return "", Position{}, err
			}
			pos.Offset = f.size
		}
		part, err := tailOf(f, f.size, need)
		if err != nil {
			return "", Position{}, err
		}
		if part != "" && !strings.HasSuffix(part, "\n") {
			part += "\n"
		}
		need -= strings.Count(part, "\n")
		out = part + out
	}
	return out, pos, nil
}

// wholeLines returns the length of the first size bytes of f up to and
// including their last newline.
func wholeLines(f io.ReaderAt, size int64) (int64, error) {
	buf := make([]byte, tailChunk)
	for size > 0 {
		n := min(size, tailChunk)
		if _, err := f.ReadAt(buf[:n], size-n); err != nil && !errors.Is(err, io.EOF) {
			return 0, err
		}
		if i := bytes.LastIndexByte(buf[:n], '\n'); i >= 0 {
			return size - n + int64(i) + 1, nil
		}
		size -= n
	}
	return 0, nil
}

// followPoll is how often Follow looks for new records.
const followPoll = 200 * time.Millisecond

// Follow calls fn with every record (without its newline) appended to the log
// at livePath after pos, until ctx is done. A rewrite of the file being read
// starts it over at the live file.
func Follow(ctx context.Context, livePath string, pos Position, fn func(line []byte)) {
	tick := time.NewTicker(followPoll)
	defer tick.Stop()
	for {
		// A failed look (no log yet, a file that can't be opened) is retried.
		if r, err := Resume(livePath, pos, nowUTC()); err == nil {
			_ = r.Lines(func(line []byte) {
				if ctx.Err() == nil {
					fn(line[:len(line)-1])
				}
			})
			pos = r.Position()
			r.Close()
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
