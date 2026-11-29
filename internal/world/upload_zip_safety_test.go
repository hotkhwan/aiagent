package world

import (
	"archive/zip"
	"bytes"
	"fmt"
	"os"
	"testing"
)

type zipEntry struct {
	name    string
	mode    os.FileMode
	method  uint16
	content []byte
}

func zipWith(t *testing.T, entries ...zipEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		h := &zip.FileHeader{Name: e.name, Method: e.method}
		if e.mode != 0 {
			h.SetMode(e.mode)
		}
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatalf("zip header: %v", err)
		}
		if _, err := w.Write(e.content); err != nil {
			t.Fatalf("zip write: %v", err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	return buf.Bytes()
}

// An archive is only stored, never unpacked here, but the agent will unpack
// it: one that is built to escape a folder, link out of it or blow up in size
// is refused at the door.
func TestIsZipRefusesHostileArchives(t *testing.T) {
	var many []zipEntry
	for i := 0; i < maxZipEntries+1; i++ {
		many = append(many, zipEntry{name: fmt.Sprintf("icons/%d.txt", i), method: zip.Store})
	}
	tests := []struct {
		name string
		body []byte
		want bool
	}{
		{"an icon pack", zipWith(t, zipEntry{name: "icons/a.svg", method: zip.Deflate, content: []byte("<svg/>")}, zipEntry{name: "icons/b.svg", method: zip.Store, content: []byte("<svg/>")}), true},
		{"a folder entry", zipWith(t, zipEntry{name: "icons/", method: zip.Store}, zipEntry{name: "icons/a.svg", method: zip.Store, content: []byte("x")}), true},
		{"an absolute name", zipWith(t, zipEntry{name: "/etc/passwd", method: zip.Store, content: []byte("x")}), false},
		{"a parent climb", zipWith(t, zipEntry{name: "icons/../../evil.sh", method: zip.Store, content: []byte("x")}), false},
		{"a leading parent climb", zipWith(t, zipEntry{name: "../evil.sh", method: zip.Store, content: []byte("x")}), false},
		{"a backslash climb", zipWith(t, zipEntry{name: `..\evil.sh`, method: zip.Store, content: []byte("x")}), false},
		{"a drive letter", zipWith(t, zipEntry{name: `C:/evil.sh`, method: zip.Store, content: []byte("x")}), false},
		{"a symlink", zipWith(t, zipEntry{name: "link", mode: os.ModeSymlink | 0o777, method: zip.Store, content: []byte("/etc/passwd")}), false},
		{"too many entries", zipWith(t, many...), false},
		{"a compression bomb", zipWith(t, zipEntry{name: "zeros.bin", method: zip.Deflate, content: make([]byte, 20<<20)}), false},
		{"a large but honest archive", zipWith(t, zipEntry{name: "photo.bin", method: zip.Store, content: bytes.Repeat([]byte("ab"), 2<<20)}), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isZip(tt.body); got != tt.want {
				t.Fatalf("isZip = %v, want %v", got, tt.want)
			}
		})
	}
}
