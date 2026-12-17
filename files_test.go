package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func noFree(string) (uint64, bool) { return 0, false }

// transfer streams paths through a real connection into a receiver.
func transfer(t *testing.T, paths []string, cancelAfter int) ([]string, error) {
	t.Helper()
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	job, err := collectFiles(paths)
	if err != nil {
		return nil, err
	}
	job.hdr.ID = 7
	go func() {
		n := 0
		streamFiles(&peer{c: a}, job, func() bool { n++; return cancelAfter > 0 && n > cancelAfter })
		a.Close()
	}()
	r := &fileReceiver{base: filepath.Join(t.TempDir(), "recv"), free: noFree}
	for {
		typ, p, err := readFrame(b, 5*time.Second, maxFrame)
		if err != nil {
			return nil, err
		}
		roots, err := r.handle(typ, p)
		if err != nil || roots != nil {
			return roots, err
		}
	}
}

func TestFileTransferRoundTrip(t *testing.T) {
	src := t.TempDir()
	big := make([]byte, 3*fileChunk+123)
	rand.Read(big)
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(src, "folder", "sub", "empty-dir"), 0o755))
	must(os.WriteFile(filepath.Join(src, "folder", "sub", "big.bin"), big, 0o644))
	must(os.WriteFile(filepath.Join(src, "folder", "empty.txt"), nil, 0o644))
	must(os.WriteFile(filepath.Join(src, "note.txt"), []byte("hello"), 0o644))

	roots, err := transfer(t, []string{filepath.Join(src, "folder"), filepath.Join(src, "note.txt")}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(roots) != 2 || filepath.Base(roots[0]) != "folder" || filepath.Base(roots[1]) != "note.txt" {
		t.Fatalf("roots = %v", roots)
	}
	got, err := os.ReadFile(filepath.Join(roots[0], "sub", "big.bin"))
	if err != nil || !bytes.Equal(got, big) {
		t.Fatalf("big file differs (%v)", err)
	}
	if st, err := os.Stat(filepath.Join(roots[0], "sub", "empty-dir")); err != nil || !st.IsDir() {
		t.Fatal("empty folder missing")
	}
	if st, err := os.Stat(filepath.Join(roots[0], "empty.txt")); err != nil || st.Size() != 0 {
		t.Fatal("empty file missing")
	}
	if b, _ := os.ReadFile(roots[1]); string(b) != "hello" {
		t.Fatal("note differs")
	}
}

func TestFileTransferCancelled(t *testing.T) {
	src := t.TempDir()
	p := filepath.Join(src, "x.bin")
	os.WriteFile(p, make([]byte, 4*fileChunk), 0o644)
	a, b := net.Pipe()
	defer b.Close()
	job, _ := collectFiles([]string{p})
	go func() {
		n := 0
		pa := &peer{c: a}
		if err := streamFiles(pa, job, func() bool { n++; return n > 2 }); err == errCancelled {
			pa.send(mFilesAbort, nil)
		}
		a.Close()
	}()
	base := filepath.Join(t.TempDir(), "recv")
	r := &fileReceiver{base: base, free: noFree}
	for {
		typ, pl, err := readFrame(b, 5*time.Second, maxFrame)
		if err != nil {
			t.Fatal("stream ended without an abort")
		}
		roots, err := r.handle(typ, pl)
		if err != nil || roots != nil {
			t.Fatalf("unexpected result %v %v", roots, err)
		}
		if typ == mFilesAbort {
			break
		}
	}
	if left, _ := os.ReadDir(base); len(left) != 0 {
		t.Fatalf("partial transfer not removed: %v", left)
	}
}

func TestFileReceiverRejectsUnsafeNames(t *testing.T) {
	for _, bad := range []string{"../evil", "a/../../evil", "/abs", "a//b", "a/./b", "nul\x00byte"} {
		h, _ := json.Marshal(filesHeader{ID: 1, Entries: []fileEntry{{Path: bad, Size: 1}}, Total: 1})
		r := &fileReceiver{base: t.TempDir(), free: noFree}
		if _, err := r.handle(mFilesBegin, h); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if got := windowsName("CON.txt"); got != "_CON.txt" {
		t.Errorf("windowsName(CON.txt) = %q", got)
	}
	if got := windowsName(`a:b?.`); got != "a_b_" {
		t.Errorf("windowsName = %q", got)
	}
}

func TestFileReceiverChecksSpace(t *testing.T) {
	h, _ := json.Marshal(filesHeader{ID: 1, Entries: []fileEntry{{Path: "a", Size: 10}}, Total: 10})
	r := &fileReceiver{base: t.TempDir(), free: func(string) (uint64, bool) { return 1 << 20, true }}
	if _, err := r.handle(mFilesBegin, h); err == nil {
		t.Fatal("accepted a transfer with no free space")
	}
}

func TestUniqueNames(t *testing.T) {
	used := map[string]bool{}
	for _, want := range []string{"a.txt", "a (2).txt", "a (3).txt"} {
		if got := uniqueName("a.txt", used); got != want {
			t.Fatalf("got %q want %q", got, want)
		}
	}
}

func TestDropFilesRoundTrip(t *testing.T) {
	in := []string{`C:\Users\me\Desktop\report.pdf`, `D:\Фото\😀 holiday`}
	out := parseDropFiles(makeDropFiles(in))
	if len(out) != 2 || out[0] != in[0] || out[1] != in[1] {
		t.Fatalf("got %q", out)
	}
	if parseDropFiles([]byte{1, 2, 3}) != nil {
		t.Fatal("accepted a truncated header")
	}
}

// Copying three times in a row must deliver only the last copy, and the
// receiver must be left with nothing from the first two.
func TestRapidCopiesDeliverOnlyTheLast(t *testing.T) {
	src := t.TempDir()
	var paths []string
	for i, size := range []int{6 * fileChunk, 6 * fileChunk, 100} {
		p := filepath.Join(src, []string{"one.bin", "two.bin", "three.txt"}[i])
		os.WriteFile(p, make([]byte, size), 0o644)
		paths = append(paths, p)
	}
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	pa := &peer{c: a}
	var fs fileSender
	quiet := func(string, bool) {}
	for _, p := range paths { // copy, copy, copy
		fs.send(pa, []string{p}, quiet)
	}
	base := filepath.Join(t.TempDir(), "recv")
	r := &fileReceiver{base: base, free: noFree}
	for {
		typ, pl, err := readFrame(b, 5*time.Second, maxFrame)
		if err != nil {
			t.Fatal(err)
		}
		roots, err := r.handle(typ, pl)
		if err != nil {
			t.Fatal(err)
		}
		if roots != nil {
			if len(roots) != 1 || filepath.Base(roots[0]) != "three.txt" {
				t.Fatalf("delivered %v, want only three.txt", roots)
			}
			break
		}
	}
	entries, _ := os.ReadDir(base)
	if len(entries) != 1 {
		t.Fatalf("receive folder holds %d transfers, want 1", len(entries))
	}
}

func TestJanitorDeletesFilesAfterClipboardMovesOn(t *testing.T) {
	old := expireAfter
	expireAfter = 20 * time.Millisecond
	defer func() { expireAfter = old }()
	dir := filepath.Join(t.TempDir(), "123")
	os.MkdirAll(dir, 0o700)
	f := filepath.Join(dir, "a.txt")
	os.WriteFile(f, []byte("x"), 0o644)

	var j receivedJanitor
	j.delivered([]string{f})
	time.Sleep(60 * time.Millisecond)
	if _, err := os.Stat(dir); err != nil {
		t.Fatal("deleted while still on the clipboard")
	}
	j.clipboardChanged()
	time.Sleep(100 * time.Millisecond)
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("not deleted after the clipboard moved on")
	}
}
