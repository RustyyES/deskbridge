package main

import (
	"encoding/binary"
	"unicode/utf16"
)

// The Windows CF_HDROP clipboard format (what Explorer puts on the clipboard
// when files are copied): a 20-byte DROPFILES header, then NUL-terminated
// UTF-16 paths, ending with an empty one. Kept OS-independent so it is tested
// everywhere.

func parseDropFiles(raw []byte) []string {
	if len(raw) < 20 {
		return nil
	}
	off := int(binary.LittleEndian.Uint32(raw[0:]))
	wide := binary.LittleEndian.Uint32(raw[16:]) != 0
	if !wide || off < 20 || off >= len(raw) {
		return nil
	}
	u := make([]uint16, (len(raw)-off)/2)
	for i := range u {
		u[i] = binary.LittleEndian.Uint16(raw[off+2*i:])
	}
	var out []string
	for start := 0; start < len(u); {
		end := start
		for end < len(u) && u[end] != 0 {
			end++
		}
		if end == start {
			break
		}
		out = append(out, string(utf16.Decode(u[start:end])))
		start = end + 1
	}
	return out
}

func makeDropFiles(paths []string) []byte {
	b := make([]byte, 20)
	binary.LittleEndian.PutUint32(b[0:], 20) // pFiles: offset of the list
	binary.LittleEndian.PutUint32(b[16:], 1) // fWide: UTF-16 names
	for _, p := range paths {
		for _, c := range utf16.Encode([]rune(p)) {
			b = binary.LittleEndian.AppendUint16(b, c)
		}
		b = append(b, 0, 0)
	}
	return append(b, 0, 0)
}
