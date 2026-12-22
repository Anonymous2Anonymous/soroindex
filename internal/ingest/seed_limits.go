package ingest

import (
	"errors"
	"fmt"
	"io"
)

// MaxSeedRecordBytes bounds one CSV record (one logical row, including any
// quoted newlines) in a seed file or data-lake export. Seed files come from
// third parties, so a single unterminated quote or a multi-gigabyte line must
// fail fast instead of being buffered whole by encoding/csv. 1 MiB is far
// above the widest real row: the Hubble Q2 export's largest column is the
// base64 instance XDR, which is bounded by the network's ledger-entry size
// limit (well under 1 MiB once encoded).
const MaxSeedRecordBytes = 1 << 20

// ErrSeedRecordTooLong means one CSV record exceeded MaxSeedRecordBytes.
var ErrSeedRecordTooLong = errors.New("seed record exceeds the length limit")

// recordLimitReader enforces a maximum record length on a CSV byte stream
// before encoding/csv sees it. It tracks RFC 4180 quote state so that a
// newline inside a quoted field does not reset the count: an escaped quote
// ("") toggles the state twice and so leaves it unchanged, which is exactly
// the CSV rule. Once the limit is crossed every later Read fails, so the
// csv.Reader can never accumulate more than limit bytes plus its own
// read-ahead buffer for one record.
type recordLimitReader struct {
	r       io.Reader
	limit   int
	cur     int
	inQuote bool
	err     error
}

func newRecordLimitReader(r io.Reader, limit int) *recordLimitReader {
	return &recordLimitReader{r: r, limit: limit}
}

func (l *recordLimitReader) Read(p []byte) (int, error) {
	if l.err != nil {
		return 0, l.err
	}
	n, err := l.r.Read(p)
	for i := 0; i < n; i++ {
		switch p[i] {
		case '"':
			l.inQuote = !l.inQuote
		case '\n':
			if !l.inQuote {
				l.cur = 0
				continue
			}
		}
		l.cur++
		if l.cur > l.limit {
			l.err = fmt.Errorf("%w (%d bytes)", ErrSeedRecordTooLong, l.limit)
			// Hand over only the bytes up to the limit; the next Read
			// reports the error.
			return i, nil
		}
	}
	return n, err
}

// validWasmHashHint reports whether a wasm_hash value from a seed file is
// usable: empty (no hint) or exactly 64 lowercase hex characters, the
// encoding of a SHA-256 digest. The caller lowercases before checking.
func validWasmHashHint(h string) bool {
	if h == "" {
		return true
	}
	if len(h) != 64 {
		return false
	}
	for i := 0; i < len(h); i++ {
		c := h[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// errorValueLimit bounds how much of an untrusted field is quoted back in an
// error message, so a 1 MiB bogus contract ID does not become a 1 MiB log line.
const errorValueLimit = 80

func truncateForError(s string) string {
	if len(s) <= errorValueLimit {
		return s
	}
	return s[:errorValueLimit] + "..."
}
