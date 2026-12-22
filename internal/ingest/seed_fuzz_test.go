package ingest

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// fuzzSeedInputLimit bounds one fuzz input. It is a few times
// MaxSeedRecordBytes so the record-limit path is reachable by mutation.
const fuzzSeedInputLimit = 4 * MaxSeedRecordBytes

// seedCSVCorpus returns the CSV inputs the seed and data-lake unit tests use,
// so mutations start from the shapes operators actually feed in.
func seedCSVCorpus() []string {
	a, b := seedCID(1), seedCID(2)
	hash := strings.Repeat("ab", 32)
	return []string{
		"contract_id,wasm_hash\n" + a + "," + hash + "\n",
		a + "\n" + b + "\n",
		a + "," + hash + "\n",
		"contract_id,contract_data_xdr,asset_code\n" + a + ",AAAA,\n",
		"contract_id\n" + a + "\n" + a + "\n",
		"id,hash\nx,y\n",
		"contract_id\n" + a + "\nGABC\n",
		"",
		"\xef\xbb\xbfcontract_id,wasm_hash\n" + knownContractID + ",\n",
		"extra1,contract_id,extra2,wasm_hash,extra3\n" + "x," + knownContractID + ",y," + strings.Repeat("A", 64) + ",z\n",
		"contract_id,wasm_hash\n" + knownContractID + ",\"" + hash + "\"\n",
		"contract_id,wasm_hash\n" + knownContractID + ",\"unterminated\n",
		"contract_id,wasm_hash\n" + knownContractID + ",zz\n",
	}
}

// checkSeedRows asserts the invariants every row a reader accepts must meet:
// a valid C... strkey, a hash hint that is empty or 64 lowercase hex, and no
// duplicate contract IDs.
func checkSeedRows(t *testing.T, rows []SeedRow) {
	t.Helper()
	seen := map[string]bool{}
	for i, r := range rows {
		if !isContractID(r.ContractID) {
			t.Fatalf("row %d: accepted invalid contract ID %q", i, r.ContractID)
		}
		if r.ContractID != strings.TrimSpace(r.ContractID) {
			t.Fatalf("row %d: contract ID not trimmed: %q", i, r.ContractID)
		}
		if !validWasmHashHint(r.WasmHash) {
			t.Fatalf("row %d: accepted invalid wasm_hash %q", i, r.WasmHash)
		}
		if seen[r.ContractID] {
			t.Fatalf("row %d: duplicate contract ID %s emitted", i, r.ContractID)
		}
		seen[r.ContractID] = true
	}
}

// checkSeedError asserts a reader error is bounded: untrusted input is never
// echoed back in full, so a hostile file cannot inflate logs.
func checkSeedError(t *testing.T, err error) {
	t.Helper()
	if n := len(err.Error()); n > 4*errorValueLimit+256 {
		t.Fatalf("error message is %d bytes: untrusted input echoed unbounded", n)
	}
}

// FuzzSeedFileSource mutates seed CSVs. Seed files are third-party input:
// every input must either yield only valid, unique rows or fail with an
// error; it must never panic, and a record over MaxSeedRecordBytes must fail
// with ErrSeedRecordTooLong.
func FuzzSeedFileSource(f *testing.F) {
	for _, s := range seedCSVCorpus() {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		if len(in) > fuzzSeedInputLimit {
			t.Skip()
		}
		var rows []SeedRow
		err := SeedFileSource{R: strings.NewReader(in)}.Rows(context.Background(), func(r SeedRow) error {
			rows = append(rows, r)
			return nil
		})
		checkSeedRows(t, rows)
		if err != nil {
			checkSeedError(t, err)
			return
		}
		if longestRecord(in) > MaxSeedRecordBytes {
			t.Fatalf("accepted a record longer than %d bytes", MaxSeedRecordBytes)
		}
	})
}

// FuzzDataLakeSource mutates data-lake exports with the same invariants as
// FuzzSeedFileSource, plus: a failed read returns no rows, because the
// source promises a malformed export seeds nothing.
func FuzzDataLakeSource(f *testing.F) {
	for _, s := range seedCSVCorpus() {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		if len(in) > fuzzSeedInputLimit {
			t.Skip()
		}
		src := &DataLakeSource{R: strings.NewReader(in), Passphrase: "Test SDF Network ; September 2015"}
		rows, err := src.Contracts(context.Background())
		if err != nil {
			if rows != nil {
				t.Fatalf("error %v returned with %d rows", err, len(rows))
			}
			checkSeedError(t, err)
			return
		}
		checkSeedRows(t, rows)
		if longestRecord(in) > MaxSeedRecordBytes {
			t.Fatalf("accepted a record longer than %d bytes", MaxSeedRecordBytes)
		}
	})
}

// longestRecord returns the longest CSV record in raw bytes, counting quoted
// newlines as part of the record, the same way recordLimitReader does.
func longestRecord(in string) int {
	longest, cur, inQuote := 0, 0, false
	for i := 0; i < len(in); i++ {
		switch in[i] {
		case '"':
			inQuote = !inQuote
		case '\n':
			if !inQuote {
				cur = 0
				continue
			}
		}
		cur++
		if cur > longest {
			longest = cur
		}
	}
	return longest
}

func TestSeedReadersRejectLongRecord(t *testing.T) {
	long := "contract_id,wasm_hash\n" + knownContractID + "," + strings.Repeat("a", MaxSeedRecordBytes) + "\n"
	quoted := "contract_id,wasm_hash\n" + knownContractID + ",\"" + strings.Repeat("a\n", MaxSeedRecordBytes/2+1) + "\"\n"
	for name, in := range map[string]string{"single line": long, "quoted newlines": quoted} {
		t.Run("seed file/"+name, func(t *testing.T) {
			err := SeedFileSource{R: strings.NewReader(in)}.Rows(context.Background(), func(SeedRow) error { return nil })
			if !errors.Is(err, ErrSeedRecordTooLong) {
				t.Fatalf("err = %v, want ErrSeedRecordTooLong", err)
			}
		})
		t.Run("data lake/"+name, func(t *testing.T) {
			_, err := (&DataLakeSource{R: strings.NewReader(in), Passphrase: "p"}).Contracts(context.Background())
			if !errors.Is(err, ErrSeedRecordTooLong) {
				t.Fatalf("err = %v, want ErrSeedRecordTooLong", err)
			}
		})
	}
}

func TestSeedReadersRejectInvalidHashHint(t *testing.T) {
	for name, h := range map[string]string{"short": "aabbcc", "non-hex": strings.Repeat("z", 64), "too long": strings.Repeat("a", 65)} {
		in := "contract_id,wasm_hash\n" + knownContractID + "," + h + "\n"
		t.Run("seed file/"+name, func(t *testing.T) {
			err := SeedFileSource{R: strings.NewReader(in)}.Rows(context.Background(), func(SeedRow) error { return nil })
			if err == nil || !strings.Contains(err.Error(), "wasm_hash") {
				t.Fatalf("err = %v, want wasm_hash error", err)
			}
		})
		t.Run("data lake/"+name, func(t *testing.T) {
			_, err := (&DataLakeSource{R: strings.NewReader(in), Passphrase: "p"}).Contracts(context.Background())
			if err == nil || !strings.Contains(err.Error(), "wasm_hash") {
				t.Fatalf("err = %v, want wasm_hash error", err)
			}
		})
	}
}

func TestTruncateForError(t *testing.T) {
	if got := truncateForError(strings.Repeat("x", 1000)); len(got) != errorValueLimit+3 {
		t.Fatalf("len = %d, want %d", len(got), errorValueLimit+3)
	}
	if got := truncateForError("short"); got != "short" {
		t.Fatalf("got %q", got)
	}
}
