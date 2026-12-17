package main

// File copy and paste. Copying files on one machine streams them to the other
// over a channel of their own (chFile), so a large transfer never delays input
// or text. The receiver stores them in a cache folder and puts them on its
// clipboard, so pasting in a file manager copies them from there.
//
// A transfer is: mFilesBegin (JSON filesHeader), then the contents of every
// file in header order as mFileData chunks, then mFilesEnd. The sender sends
// mFilesAbort when a newer copy supersedes it; the receiver sends
// mFilesReject when it cannot take the files.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	maxFilesTotal = 2 << 30 // per copy; bigger copies are not sent
	maxFileCount  = 10000
	fileChunk     = 1 << 20
	notifyAbove   = 20 << 20 // show a notification for transfers at least this big
)

type fileEntry struct {
	Path string `json:"path"` // relative, '/'-separated
	Size int64  `json:"size"`
	Dir  bool   `json:"dir,omitempty"`
}

type filesHeader struct {
	ID      uint64      `json:"id"`
	Entries []fileEntry `json:"entries"`
	Total   int64       `json:"total"`
}

func (h *filesHeader) describe() string {
	files := 0
	for _, e := range h.Entries {
		if !e.Dir {
			files++
		}
	}
	s := "1 file"
	if files != 1 {
		s = fmt.Sprintf("%d files", files)
	}
	return fmt.Sprintf("%s (%s)", s, humanSize(h.Total))
}

func humanSize(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d bytes", n)
}

type fileJob struct {
	hdr filesHeader
	src []string // source path per entry; "" for folders
}

// collectFiles lists the copied files and folders (recursively). Unreadable
// entries, links and special files are skipped.
func collectFiles(paths []string) (*fileJob, error) {
	job := &fileJob{}
	used := map[string]bool{}
	add := func(rel, src string, size int64, dir bool) error {
		if len(job.hdr.Entries) >= maxFileCount {
			return fmt.Errorf("more than %d files", maxFileCount)
		}
		job.hdr.Total += size
		if job.hdr.Total > maxFilesTotal {
			return fmt.Errorf("more than %s in one copy", humanSize(maxFilesTotal))
		}
		job.hdr.Entries = append(job.hdr.Entries, fileEntry{Path: rel, Size: size, Dir: dir})
		job.src = append(job.src, src)
		return nil
	}
	for _, top := range paths {
		st, err := os.Stat(top)
		if err != nil {
			continue
		}
		name := uniqueName(filepath.Base(filepath.Clean(top)), used)
		if !st.IsDir() {
			if st.Mode().IsRegular() {
				if err := add(name, top, st.Size(), false); err != nil {
					return nil, err
				}
			}
			continue
		}
		err = filepath.WalkDir(top, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil // unreadable: skip it, keep the rest
			}
			rel, _ := filepath.Rel(top, p)
			r := name
			if rel != "." {
				r = name + "/" + filepath.ToSlash(rel)
			}
			switch {
			case d.IsDir():
				return add(r, "", 0, true)
			case d.Type().IsRegular():
				info, err := d.Info()
				if err != nil {
					return nil
				}
				return add(r, p, info.Size(), false)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	if len(job.hdr.Entries) == 0 {
		return nil, errors.New("nothing readable to send")
	}
	return job, nil
}

func uniqueName(name string, used map[string]bool) string {
	if name == "" || name == "." || name == string(filepath.Separator) {
		name = "files"
	}
	n, ext := name, filepath.Ext(name)
	for i := 2; used[n]; i++ {
		n = fmt.Sprintf("%s (%d)%s", strings.TrimSuffix(name, ext), i, ext)
	}
	used[n] = true
	return n
}

var errCancelled = errors.New("cancelled")

// fileSender runs one outgoing transfer at a time; a newer copy (or any other
// clipboard change) cancels the one in flight.
type fileSender struct {
	mu  sync.Mutex
	gen atomic.Uint64

	lastMu   sync.Mutex
	lastList string
	lastAt   time.Time
}

func (s *fileSender) cancel() { s.gen.Add(1) }

func (s *fileSender) send(p *peer, paths []string, notify func(msg string, popup bool)) {
	if p == nil {
		s.cancel()
		return
	}
	// Explorer can report one copy twice; don't restart the same transfer.
	list := strings.Join(paths, "\x00")
	s.lastMu.Lock()
	dup := list == s.lastList && time.Since(s.lastAt) < 3*time.Second
	s.lastList, s.lastAt = list, time.Now()
	s.lastMu.Unlock()
	if dup {
		return
	}
	my := s.gen.Add(1)
	go func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.gen.Load() != my {
			return
		}
		job, err := collectFiles(paths)
		if err != nil {
			notify("Copied files not sent: "+err.Error(), true)
			return
		}
		job.hdr.ID = uint64(time.Now().UnixNano())
		big := job.hdr.Total >= notifyAbove
		notify("Sending "+job.hdr.describe(), big)
		start := time.Now()
		err = streamFiles(p, job, func() bool { return s.gen.Load() != my })
		switch {
		case errors.Is(err, errCancelled):
			p.send(mFilesAbort, nil)
		case err != nil:
			p.send(mFilesAbort, nil)
			notify("Copied files not sent: "+err.Error(), true)
		default:
			notify(fmt.Sprintf("Sent %s in %.1fs", job.hdr.describe(), time.Since(start).Seconds()), false)
		}
	}()
}

func streamFiles(p *peer, job *fileJob, cancelled func() bool) error {
	hb, err := json.Marshal(job.hdr)
	if err != nil {
		return err
	}
	if err := p.send(mFilesBegin, hb); err != nil {
		return err
	}
	buf := make([]byte, fileChunk)
	for i, e := range job.hdr.Entries {
		if e.Dir || e.Size == 0 {
			continue
		}
		if err := streamOne(p, job.src[i], e.Size, buf, cancelled); err != nil {
			return err
		}
	}
	return p.send(mFilesEnd, nil)
}

func streamOne(p *peer, src string, size int64, buf []byte, cancelled func() bool) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	for left := size; left > 0; {
		if cancelled() {
			return errCancelled
		}
		n, err := io.ReadFull(f, buf[:min(int64(len(buf)), left)])
		if n > 0 {
			if err := p.send(mFileData, buf[:n]); err != nil {
				return err
			}
			left -= int64(n)
		}
		if err != nil {
			return fmt.Errorf("%s changed while it was being sent", filepath.Base(src))
		}
	}
	return nil
}

// fileReceiver writes an incoming transfer below base/<id>/. Only the newest
// transfer is kept: starting one deletes the folders of earlier ones.
type fileReceiver struct {
	base string
	free func(dir string) (uint64, bool)

	hdr  *filesHeader
	dir  string
	idx  int
	cur  *os.File
	left int64
}

// handle processes one frame. It returns the top-level paths once a
// transfer is complete; on error the partial transfer is deleted.
func (r *fileReceiver) handle(t byte, p []byte) (roots []string, err error) {
	switch t {
	case mFilesBegin:
		r.reset(true)
		err = r.begin(p)
	case mFileData:
		if r.hdr == nil {
			return nil, nil // the rest of a transfer that already failed
		}
		err = r.write(p)
	case mFilesEnd:
		if r.hdr == nil {
			return nil, nil
		}
		if r.cur != nil || r.idx < len(r.hdr.Entries) {
			err = errors.New("transfer ended early")
			break
		}
		roots = r.roots()
		r.reset(false)
		return roots, nil
	case mFilesAbort:
		r.reset(true)
	}
	if err != nil {
		r.reset(true)
	}
	return nil, err
}

func (r *fileReceiver) begin(p []byte) error {
	var h filesHeader
	if err := json.Unmarshal(p, &h); err != nil {
		return err
	}
	var total int64
	if len(h.Entries) == 0 || len(h.Entries) > maxFileCount {
		return errors.New("bad file list")
	}
	for _, e := range h.Entries {
		if e.Size < 0 || (e.Dir && e.Size != 0) {
			return errors.New("bad file list")
		}
		if _, err := localRel(e.Path); err != nil {
			return err
		}
		total += e.Size
	}
	if total != h.Total || total > maxFilesTotal {
		return errors.New("bad file list")
	}
	if err := os.MkdirAll(r.base, 0o700); err != nil {
		return err
	}
	if old, err := os.ReadDir(r.base); err == nil {
		for _, o := range old {
			os.RemoveAll(filepath.Join(r.base, o.Name()))
		}
	}
	if free, ok := r.free(r.base); ok && uint64(total)+256<<20 > free {
		return fmt.Errorf("not enough free disk space for %s", humanSize(total))
	}
	r.dir = filepath.Join(r.base, fmt.Sprint(h.ID))
	if err := os.MkdirAll(r.dir, 0o700); err != nil {
		return err
	}
	r.hdr = &h
	return r.advance()
}

// advance creates folders and empty files up to the next file with content.
func (r *fileReceiver) advance() error {
	for r.idx < len(r.hdr.Entries) {
		e := r.hdr.Entries[r.idx]
		dst, err := r.local(e.Path)
		if err != nil {
			return err
		}
		if e.Dir {
			if err := os.MkdirAll(dst, 0o755); err != nil {
				return err
			}
			r.idx++
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		f, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		if e.Size == 0 {
			f.Close()
			r.idx++
			continue
		}
		r.cur, r.left = f, e.Size
		return nil
	}
	return nil
}

func (r *fileReceiver) write(p []byte) error {
	for len(p) > 0 {
		if r.cur == nil {
			return errors.New("more data than announced")
		}
		n := int(min(int64(len(p)), r.left))
		if _, err := r.cur.Write(p[:n]); err != nil {
			return err
		}
		p, r.left = p[n:], r.left-int64(n)
		if r.left == 0 {
			err := r.cur.Close()
			r.cur = nil
			if err != nil {
				return err
			}
			r.idx++
			if err := r.advance(); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *fileReceiver) roots() []string {
	seen := map[string]bool{}
	var out []string
	for _, e := range r.hdr.Entries {
		top := strings.SplitN(e.Path, "/", 2)[0]
		if !seen[top] {
			seen[top] = true
			if p, err := r.local(top); err == nil {
				out = append(out, p)
			}
		}
	}
	return out
}

func (r *fileReceiver) reset(discard bool) {
	if r.cur != nil {
		r.cur.Close()
		r.cur = nil
	}
	if discard && r.dir != "" {
		os.RemoveAll(r.dir)
	}
	r.hdr, r.dir, r.idx, r.left = nil, "", 0, 0
}

func (r *fileReceiver) local(rel string) (string, error) {
	parts, err := localRel(rel)
	if err != nil {
		return "", err
	}
	p := filepath.Join(append([]string{r.dir}, parts...)...)
	if !strings.HasPrefix(p, r.dir+string(filepath.Separator)) {
		return "", errors.New("unsafe file name")
	}
	return p, nil
}

// localRel validates a received relative path and adapts each name to this
// OS. Names can never climb out of the receive folder.
func localRel(rel string) ([]string, error) {
	parts := strings.Split(rel, "/")
	for i, c := range parts {
		if c == "" || c == "." || c == ".." || strings.ContainsRune(c, 0) {
			return nil, fmt.Errorf("unsafe file name %q", rel)
		}
		if runtime.GOOS == "windows" {
			c = windowsName(c)
		}
		parts[i] = c
	}
	return parts, nil
}

func windowsName(c string) string {
	c = strings.Map(func(r rune) rune {
		if r < 32 || strings.ContainsRune(`<>:"/\|?*`, r) {
			return '_'
		}
		return r
	}, c)
	c = strings.TrimRight(c, " .")
	if c == "" {
		return "_"
	}
	base := strings.ToUpper(strings.SplitN(c, ".", 2)[0])
	switch base {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return "_" + c
	}
	return c
}

// expireAfter is how long received files are kept once the clipboard no
// longer refers to them: long enough for a paste still copying them to finish.
var expireAfter = 10 * time.Minute

// receivedJanitor deletes delivered files after the clipboard has moved on,
// so files copied and then pasted on the same machine do not linger on the
// other one.
type receivedJanitor struct {
	mu  sync.Mutex
	dir string
}

// delivered records the transfer that is now on the clipboard.
func (j *receivedJanitor) delivered(roots []string) {
	if len(roots) == 0 {
		return
	}
	j.mu.Lock()
	j.dir = filepath.Dir(roots[0])
	j.mu.Unlock()
}

// clipboardChanged is called when this machine's clipboard gets something new.
func (j *receivedJanitor) clipboardChanged() {
	j.mu.Lock()
	d := j.dir
	j.dir = ""
	j.mu.Unlock()
	if d != "" {
		time.AfterFunc(expireAfter, func() { os.RemoveAll(d) })
	}
}
