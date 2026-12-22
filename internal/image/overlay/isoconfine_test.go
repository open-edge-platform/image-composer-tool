package overlay

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadConfinedFileEnforcesTheSizeLimit(t *testing.T) {
	root := t.TempDir()
	const limit = 64
	for name, size := range map[string]int{"empty": 0, "below": limit - 1, "at": limit, "above": limit + 1, "far-above": 10 * limit} {
		if err := os.WriteFile(filepath.Join(root, name), bytes.Repeat([]byte("a"), size), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	tests := []struct {
		file    string
		wantErr bool
	}{
		{"empty", false}, {"below", false}, {"at", false}, {"above", true}, {"far-above", true},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			data, err := readConfinedFile(root, tt.file, limit)
			if tt.wantErr {
				if err == nil || !strings.Contains(err.Error(), "larger than") {
					t.Fatalf("err = %v, want the size refused", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if st, _ := os.Stat(filepath.Join(root, tt.file)); int64(len(data)) != st.Size() {
				t.Fatalf("read %d bytes of %d", len(data), st.Size())
			}
		})
	}
}

func TestReadConfinedFileReportsAMissingFileAndFollowsLinksInsideTheRoot(t *testing.T) {
	root := t.TempDir()
	if _, err := readConfinedFile(root, "absent", 16); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("err = %v, want fs.ErrNotExist", err)
	}
	if err := os.WriteFile(filepath.Join(root, "real"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real", filepath.Join(root, "alias")); err != nil {
		t.Fatal(err)
	}
	data, err := readConfinedFile(root, "alias", 16)
	if err != nil || string(data) != "hello" {
		t.Fatalf("data = %q, err = %v", data, err)
	}
}
