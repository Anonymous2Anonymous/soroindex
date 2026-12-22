package store

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"
)

// TestReadOnlyOpenFollowsWriterWithoutWriteAccess reproduces the compose.yaml
// deployment (issue #272): sync writes the database in WAL mode while serve
// opens the same files with no write access to them or to their directory, as
// a read-only volume mount gives it. SQLite's WAL readers normally write the
// -shm index; since SQLite 3.22 a reader that cannot open -shm for writing
// falls back to a read-only -shm and rebuilds a private index from the -wal
// file on each read transaction. The test proves that fallback works through
// this module's driver: the read-only store opens, sees every batch the writer
// commits afterwards (before and after a checkpoint moves pages from -wal into
// the database file), and leaves the files untouched.
//
// It must run as a non-root user: root ignores the permission bits that stand
// in for the read-only mount here. On Windows the directory bits are ignored,
// so only the files are read-only; the -shm fallback is the same.
func TestReadOnlyOpenFollowsWriterWithoutWriteAccess(t *testing.T) {
	if runtime.GOOS != "windows" && os.Geteuid() == 0 {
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
	t.Cleanup(func() { _ = writer.Close() })

	commit := func(ledger uint32) {
		t.Helper()
		tx, err := writer.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.SetLastLedger(ctx, ledger); err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	commit(100)

	// The writer keeps its descriptors open, as the running sync container
	// does; from here on nothing may open these paths for writing.
	files := []string{path, path + "-wal", path + "-shm"}
	for _, f := range files {
		if _, err := os.Stat(f); err != nil {
			t.Fatalf("writer did not create %s: %v", filepath.Base(f), err)
		}
	}
	for _, f := range files {
		if err := os.Chmod(f, 0o444); err != nil { // #nosec G302 -- read-only files stand in for the read-only mount
			t.Fatal(err)
		}
	}
	if err := os.Chmod(dir, 0o555); err != nil { // #nosec G302 -- read-only directory is the point of the test
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(dir, 0o750) // #nosec G302 -- restore so t.TempDir can remove it
		for _, f := range files {
			_ = os.Chmod(f, 0o600)
		}
	})
	if probe, err := os.OpenFile(path+"-shm", os.O_RDWR, 0); err == nil { // #nosec G304 -- path is inside t.TempDir
		_ = probe.Close()
		t.Fatal("-shm is still writable; the test would not exercise the read-only fallback")
	}

	reader, err := Open(ctx, path, Options{Passphrase: testnet, ReadOnly: true})
	if err != nil {
		t.Fatalf("read-only open without write access: %v", err)
	}
	defer func() { _ = reader.Close() }()

	read := func(want uint32) {
		t.Helper()
		got, err := reader.State(ctx, KeyLastLedger)
		if err != nil {
			t.Fatalf("read last_ledger: %v", err)
		}
		if got != strconv.FormatUint(uint64(want), 10) {
			t.Fatalf("reader sees last_ledger %s, want %d", got, want)
		}
		t.Logf("reader sees last_ledger=%s", got)
	}
	read(100)

	commit(101)
	read(101)

	if _, err := writer.DB.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatalf("checkpoint: %v", err)
	}
	read(101)
	commit(102)
	read(102)

	// mode=ro still refuses writes through the reader itself.
	if _, err := reader.DB.ExecContext(ctx, "CREATE TABLE probe (x INTEGER)"); err == nil {
		t.Fatal("read-only store accepted a write")
	}
}

// TestWalMissing covers the header check behind ErrReadOnlyNoWAL on every
// platform, including Windows, where directory permissions cannot reproduce
// the open failure itself.
func TestWalMissing(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	dir := t.TempDir()

	path := filepath.Join(dir, "wal.db")
	s, err := Open(ctx, path, Options{Passphrase: testnet})
	if err != nil {
		t.Fatal(err)
	}
	if walMissing(path) {
		t.Error("walMissing is true while a writer holds -wal open")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if !walMissing(path) {
		t.Error("walMissing is false for a WAL-mode database after a clean close")
	}

	short := filepath.Join(dir, "short.db")
	if err := os.WriteFile(short, []byte("SQLite"), 0o600); err != nil {
		t.Fatal(err)
	}
	if walMissing(short) {
		t.Error("walMissing is true for a file shorter than the header")
	}
	if walMissing(filepath.Join(dir, "absent.db")) {
		t.Error("walMissing is true for a missing database")
	}
	rollback := filepath.Join(dir, "rollback.db")
	header := make([]byte, 100)
	header[18], header[19] = 1, 1
	if err := os.WriteFile(rollback, header, 0o600); err != nil {
		t.Fatal(err)
	}
	if walMissing(rollback) {
		t.Error("walMissing is true for a rollback-journal database")
	}
}
