package fs

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/kaddieorg/kaddie/pkg/sessionstore"
)

func readLines(t *testing.T, s *Store, id sessionstore.SessionID) [][]byte {
	t.Helper()
	it, err := s.Read(context.Background(), id, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer it.Close()
	var out [][]byte
	for it.Next() {
		out = append(out, append([]byte(nil), it.Line()...))
	}
	if err := it.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func seeded(t *testing.T) (root string, id sessionstore.SessionID, logFile string) {
	t.Helper()
	root = t.TempDir()
	id = "ses_recover"
	s, err := Open(root, Options{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := s.Append(ctx, id, 0, [][]byte{[]byte("a"), []byte("bb")}); err != nil {
		t.Fatal(err)
	}
	if err := s.Append(ctx, id, 2, [][]byte{[]byte("ccc")}); err != nil {
		t.Fatal(err)
	}
	return root, id, s.logPath(keyOf(id))
}

func TestTornTailIsTruncatedOnReopen(t *testing.T) {
	for _, tc := range []struct {
		name string
		tear func(path string) error
	}{
		{"partial frame", func(p string) error {
			fi, err := os.Stat(p)
			if err != nil {
				return err
			}
			return os.Truncate(p, fi.Size()-3)
		}},
		{"zero fill", func(p string) error {
			f, err := os.OpenFile(p, os.O_WRONLY|os.O_APPEND, 0)
			if err != nil {
				return err
			}
			defer f.Close()
			_, err = f.Write(make([]byte, 40))
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, id, logFile := seeded(t)
			if err := tc.tear(logFile); err != nil {
				t.Fatal(err)
			}
			s, err := Open(root, Options{})
			if err != nil {
				t.Fatal(err)
			}
			want := [][]byte{[]byte("a"), []byte("bb"), []byte("ccc")}
			if tc.name == "partial frame" {
				want = want[:2]
			}
			got := readLines(t, s, id)
			if len(got) != len(want) {
				t.Fatalf("%d lines, want %d", len(got), len(want))
			}
			for i := range want {
				if !bytes.Equal(got[i], want[i]) {
					t.Fatalf("line %d = %q, want %q", i+1, got[i], want[i])
				}
			}
			if err := s.Append(context.Background(), id, uint64(len(want)), [][]byte{[]byte("next")}); err != nil {
				t.Fatalf("append after recovery: %v", err)
			}
			fi, err := os.Stat(logFile)
			if err != nil {
				t.Fatal(err)
			}
			reopened, err := Open(root, Options{})
			if err != nil {
				t.Fatal(err)
			}
			if n := len(readLines(t, reopened, id)); n != len(want)+1 {
				t.Fatalf("after append and reopen %d lines, want %d (log is %d bytes)", n, len(want)+1, fi.Size())
			}
		})
	}
}

func TestCorruptionBeforeValidDataFailsLoudly(t *testing.T) {
	root, id, logFile := seeded(t)
	data, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	data[frameHeaderBytes+4+linePrefixBytes] ^= 0xff
	if err := os.WriteFile(logFile, data, 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(root, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Read(context.Background(), id, 0); !errors.Is(err, sessionstore.ErrCorrupt) {
		t.Fatalf("read of a corrupt transcript: %v, want ErrCorrupt", err)
	}
	after, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after, data) {
		t.Fatal("a corrupt transcript was modified instead of left for the operator")
	}
}

func TestDeleteInterruptedAfterTheFirstRemovalLeavesNoListedSummary(t *testing.T) {
	root, id, logFile := seeded(t)
	ctx := context.Background()
	s, err := Open(root, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PutSummary(ctx, id, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(logFile); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(logFile, "blocker"), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := s.Delete(ctx, id); err == nil {
		t.Fatal("delete succeeded although the transcript could not be removed")
	}
	if _, err := s.GetSummary(ctx, id); !errors.Is(err, sessionstore.ErrNotFound) {
		t.Fatalf("summary after the interrupted delete: %v", err)
	}
	page, err := s.ListSummaries(ctx, sessionstore.PageRequest{})
	if err != nil || len(page.Items) != 0 {
		t.Fatalf("listed %d summaries, err %v", len(page.Items), err)
	}
}

func TestFilesAreNamedByHashOfID(t *testing.T) {
	root := t.TempDir()
	s, err := Open(root, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Append(context.Background(), "../../escape", 0, [][]byte{[]byte("x")}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "..", "..", "escape")); err == nil {
		t.Fatal("id was used as a path")
	}
	matches, err := filepath.Glob(filepath.Join(root, "??", "*.log"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("log files = %v, %v", matches, err)
	}
}
