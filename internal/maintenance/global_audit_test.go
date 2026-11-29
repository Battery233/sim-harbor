package maintenance

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/Battery233/sim-harbor/internal/fileops"
)

func TestRestorePublicationCannotReplaceAnUnexpectedDatabase(t *testing.T) {
	dir := t.TempDir()
	pending, target := filepath.Join(dir, ".sim.db.pending"), filepath.Join(dir, "sim.db")
	if err := os.WriteFile(pending, []byte("new synthetic snapshot"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("preserve unexpected database"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := fileops.Publish(pending, target); !errors.Is(err, os.ErrExist) {
		t.Fatal("publication replaced existing file", err)
	}
	b, err := os.ReadFile(target)
	if err != nil || string(b) != "preserve unexpected database" {
		t.Fatal("original changed", err)
	}
	if _, err := os.Stat(pending); err != nil {
		t.Fatal("failed publication discarded pending snapshot", err)
	}
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if err := fileops.Publish(pending, target); err != nil {
		t.Fatal(err)
	}
	b, err = os.ReadFile(target)
	if err != nil || string(b) != "new synthetic snapshot" {
		t.Fatal("completed snapshot not published", err)
	}
	if _, err := os.Stat(pending); !os.IsNotExist(err) {
		t.Fatal("pending file left after publication", err)
	}
}

func TestOfflineBackupVisibleOnlyAfterCompleteCopy(t *testing.T) {
	for _, fail := range []bool{false, true} {
		dir := t.TempDir()
		target := filepath.Join(dir, "backup.zip")
		r, w := io.Pipe()
		done := make(chan error, 1)
		go func() { done <- publishBackup(t.Context(), target, r) }()
		if _, err := w.Write([]byte("synthetic first chunk")); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(target); !os.IsNotExist(err) {
			t.Fatal("partial backup visible", err)
		}
		if fail {
			w.CloseWithError(io.ErrUnexpectedEOF)
		} else {
			w.Close()
		}
		err := <-done
		if fail != (err != nil) {
			t.Fatal("incorrect publication result", fail, err)
		}
		files, err := os.ReadDir(dir)
		if err != nil || (fail && len(files) != 0) || (!fail && (len(files) != 1 || files[0].Name() != "backup.zip")) {
			t.Fatal("left invalid output", files, err)
		}
	}
}
