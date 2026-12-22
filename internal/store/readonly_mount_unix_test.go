//go:build unix

package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestReadOnlyOpenWithoutWriterNeedsWAL records the one case in which a
// reader with no write access cannot open the database (issue #272). When the
// last writer closes cleanly SQLite checkpoints and deletes -wal and -shm; a
// read-only open then has to create them and cannot, so it fails with
// ErrReadOnlyNoWAL. Once a writer opens the database again the files exist
// and the same read-only open succeeds. serve's --wait-for-db retries on this
// error, which is what lets compose.yaml start serve next to a starting sync.
func TestReadOnlyOpenWithoutWriterNeedsWAL(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses file permissions; run as a non-root user")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	dir := filepath.Join(t.TempDir(), "data")
	if err := os.Mkdir(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "testnet.db")
	writer, err := Open(ctx, path, Options{Passphrase: testnet})
	if err != nil {
		t.Fatal(err)
	}
	tx, err := writer.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.SetLastLedger(ctx, 100); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + "-wal"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a clean writer close left -wal behind (stat err %v); the case under test needs it gone", err)
	}

	readOnlyDir := func() {
		t.Helper()
		if err := os.Chmod(dir, 0o555); err != nil { // #nosec G302 -- read-only directory is the point of the test
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o750) }) // #nosec G302 -- restore so t.TempDir can remove it
	readOnlyDir()

	_, err = Open(ctx, path, Options{Passphrase: testnet, ReadOnly: true})
	if !errors.Is(err, ErrReadOnlyNoWAL) {
		t.Fatalf("read-only open with no writer and no -wal: err = %v, want ErrReadOnlyNoWAL", err)
	}
	t.Logf("no writer, read-only directory: %v", err)

	// A writer (sync starting) recreates -wal and -shm; the reader then opens.
	if err := os.Chmod(dir, 0o750); err != nil { // #nosec G302 -- the writer needs to create files
		t.Fatal(err)
	}
	writer, err = Open(ctx, path, Options{Passphrase: testnet})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Close() })
	readOnlyDir()
	reader, err := Open(ctx, path, Options{Passphrase: testnet, ReadOnly: true})
	if err != nil {
		t.Fatalf("read-only open with a writer running: %v", err)
	}
	defer func() { _ = reader.Close() }()
	got, err := reader.State(ctx, KeyLastLedger)
	if err != nil || got != "100" {
		t.Fatalf("last_ledger = %q, %v; want 100", got, err)
	}
	t.Logf("writer running, read-only directory: open ok, last_ledger=%s", got)
}
