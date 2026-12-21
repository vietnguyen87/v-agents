package agent

import (
	"bufio"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// DayUsage is the tokens one session file records for one local day (Day is "2006-01-02").
// InputTokens is the uncached input, as in Usage.
type DayUsage struct {
	Day                 string
	InputTokens         int64
	OutputTokens        int64
	CacheReadTokens     int64
	CacheCreationTokens int64
}

// SessionFile is one session file an agent keeps on disk, with what tells a changed file.
type SessionFile struct {
	Path    string
	ModTime time.Time
	Size    int64
}

// SessionUsageScanner is implemented by providers whose agent keeps every session's token use
// on disk, in hostd's tasks or not (Claude's transcripts, Codex's rollouts), so usage covers
// the whole machine. SessionDays splits one file's tokens by the local day (in loc) they were
// spent; a file in a format it does not know gives no days, not an error.
type SessionUsageScanner interface {
	SessionFiles() ([]SessionFile, error)
	SessionDays(path string, loc *time.Location) ([]DayUsage, error)
}

// WalkSessionFiles lists the regular files under root whose name match accepts. A missing
// root is no files; an unreadable directory or entry below it is skipped.
func WalkSessionFiles(root string, match func(name string) bool) ([]SessionFile, error) {
	var out []SessionFile
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if path == root {
				return err
			}
			return nil
		}
		if !d.Type().IsRegular() || !match(d.Name()) {
			return nil
		}
		if fi, err := d.Info(); err == nil {
			out = append(out, SessionFile{Path: path, ModTime: fi.ModTime(), Size: fi.Size()})
		}
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return out, err
}

// EachLine calls fn with each line of the file at path, without its newline; a line longer
// than maxLine is skipped whole (agents store whole command outputs inline). fn must not keep
// the slice.
func EachLine(path string, maxLine int, fn func(line []byte)) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 64<<10)
	var long []byte
	skip := false
	for {
		chunk, err := r.ReadSlice('\n')
		switch {
		case errors.Is(err, bufio.ErrBufferFull):
			if !skip {
				long = append(long, chunk...)
				if len(long) > maxLine {
					long, skip = long[:0], true
				}
			}
			continue
		case err != nil && !errors.Is(err, io.EOF):
			return err
		}
		line := chunk
		if len(long) > 0 {
			line = append(long, chunk...)
		}
		if !skip && len(line) <= maxLine+1 {
			n := len(line)
			if n > 0 && line[n-1] == '\n' {
				n--
			}
			if n > 0 {
				fn(line[:n])
			}
		}
		long, skip = long[:0], false
		if err != nil { // io.EOF
			return nil
		}
	}
}
