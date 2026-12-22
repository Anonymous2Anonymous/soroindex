package store

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

// upgradeFilterFixture writes three contracts whose upgrades exercise every
// branch of the SEP filter (issue #273):
//
//	A: h1 (declares 41, match) @10 -> h2 (declares 41, match) @20 -> h3 (no claim, match) @30
//	B: h1 @15 -> h4 (declares 41, partial) @25
//	C: h5 (nothing) @12 -> h6 (nothing) @22
//
// h2 also has a partial row under a ruleset that is no longer loaded; the
// filter must ignore it.
func upgradeFilterFixture(t *testing.T) (*Store, map[string]string, map[int]string) {
	t.Helper()
	s, _ := openTest(t)
	ctx := context.Background()
	ids := map[string]string{}
	for i, name := range []string{"A", "B", "C"} {
		id, err := fixtureContractID(i + 1)
		if err != nil {
			t.Fatal(err)
		}
		ids[name] = id
	}
	hash := func(c byte) string { return strings.Repeat(string(c), 64) }
	h1, h2, h3, h4, h5, h6 := hash('1'), hash('2'), hash('3'), hash('4'), hash('5'), hash('6')
	const current = "sep41-v0.5.2"
	rulesets := map[int]string{41: current}

	tx, err := s.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, h := range []string{h1, h2, h3, h4, h5, h6} {
		if err := tx.UpsertWasm(ctx, WasmRow{Hash: h, FirstSeenLedger: 1, ParseStatus: "ok", ParserVersion: "1"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, h := range []string{h1, h2, h4} {
		if err := tx.ReplaceClaims(ctx, h, "sep47-meta", []ClaimRow{{SEP: 41, RawToken: "41"}}); err != nil {
			t.Fatal(err)
		}
	}
	match := func(h, version, status string) {
		t.Helper()
		if err := tx.UpsertMatch(ctx, MatchRow{Hash: h, SEP: 41, RulesetVersion: version, Status: status, MissingJSON: "[]", MismatchedJSON: "[]", MatchedVariantsJSON: "{}", ComputedAt: "2026-12-22T00:00:00Z"}); err != nil {
			t.Fatal(err)
		}
	}
	match(h1, current, "match")
	match(h2, current, "match")
	match(h2, "sep41-v0.4.0", "partial")
	match(h3, current, "match")
	match(h4, current, "partial")

	versions := []struct {
		id   string
		hash string
		at   uint32
	}{
		{ids["A"], h1, 10}, {ids["C"], h5, 12}, {ids["B"], h1, 15}, {ids["A"], h2, 20},
		{ids["C"], h6, 22}, {ids["B"], h4, 25}, {ids["A"], h3, 30},
	}
	for _, v := range versions {
		if err := tx.UpsertContract(ctx, ContractRow{ID: v.id, Kind: "wasm", CurrentWasmHash: v.hash, UpdatedLedger: v.at}); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.SetVersion(ctx, Version{ContractID: v.id, WasmHash: v.hash, FromLedger: v.at}); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return s, ids, rulesets
}

func TestVersionChangesFiltered(t *testing.T) {
	s, ids, rulesets := upgradeFilterFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	tests := []struct {
		name  string
		after uint32
		f     UpgradeFilter
		want  []uint32
	}{
		{"no filter returns every change", 0, UpgradeFilter{}, []uint32{10, 12, 15, 20, 22, 25, 30}},
		{"one contract", 0, UpgradeFilter{ContractIDs: []string{ids["A"]}}, []uint32{10, 20, 30}},
		{"contract list is OR", 0, UpgradeFilter{ContractIDs: []string{ids["C"], ids["B"]}}, []uint32{12, 15, 22, 25}},
		// A@10 and B@15 are creations declaring 41; A@20 changes nothing;
		// A@30 drops the declaration; B@25 keeps it but match -> partial.
		{"sep keeps declared or inferred changes", 0, UpgradeFilter{SEPs: []int{41}, Rulesets: rulesets}, []uint32{10, 15, 25, 30}},
		{"sep and contract combine with AND", 0, UpgradeFilter{ContractIDs: []string{ids["A"]}, SEPs: []int{41}, Rulesets: rulesets}, []uint32{10, 30}},
		{"sep no upgrade touches", 0, UpgradeFilter{SEPs: []int{46}, Rulesets: rulesets}, nil},
		{"sep list matches any listed SEP", 0, UpgradeFilter{SEPs: []int{46, 41}, Rulesets: rulesets}, []uint32{10, 15, 25, 30}},
		{"resume after a ledger keeps the filter", 15, UpgradeFilter{SEPs: []int{41}, Rulesets: rulesets}, []uint32{25, 30}},
		{"resume with contract filter", 20, UpgradeFilter{ContractIDs: []string{ids["A"]}}, []uint32{30}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := s.VersionChangesFiltered(ctx, tc.after, 1000, tc.f)
			if err != nil {
				t.Fatal(err)
			}
			var ledgers []uint32
			for _, c := range got {
				ledgers = append(ledgers, c.Ledger)
			}
			if !reflect.DeepEqual(ledgers, tc.want) {
				t.Fatalf("ledgers = %v, want %v", ledgers, tc.want)
			}
		})
	}

	t.Run("inferred status under an unloaded ruleset is ignored", func(t *testing.T) {
		// With no ruleset loaded for 41, only the declaration changes count:
		// A@10, B@15 (created declaring) and A@30 (dropped it).
		got, err := s.VersionChangesFiltered(ctx, 0, 1000, UpgradeFilter{SEPs: []int{41}})
		if err != nil {
			t.Fatal(err)
		}
		var ledgers []uint32
		for _, c := range got {
			ledgers = append(ledgers, c.Ledger)
		}
		if want := []uint32{10, 15, 30}; !reflect.DeepEqual(ledgers, want) {
			t.Fatalf("ledgers = %v, want %v", ledgers, want)
		}
	})

	t.Run("invalid filters are rejected", func(t *testing.T) {
		tooMany := make([]string, MaxLookupIDs+1)
		for i := range tooMany {
			tooMany[i] = ids["A"]
		}
		for name, f := range map[string]UpgradeFilter{
			"bad contract ID":    {ContractIDs: []string{"CNOTACONTRACT"}},
			"too many contracts": {ContractIDs: tooMany},
			"too many SEPs":      {SEPs: make([]int, 101)},
		} {
			if _, err := s.VersionChangesFiltered(ctx, 0, 1000, f); !errors.Is(err, ErrBadQuery) {
				t.Errorf("%s: err = %v, want ErrBadQuery", name, err)
			}
		}
	})
}

func TestVersionChangesPagesEndOnWholeLedgers(t *testing.T) {
	s, _ := openTest(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	tx, err := s.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Ledger 10 has one change, ledger 20 has three.
	for i, at := range []uint32{10, 20, 20, 20} {
		id, err := fixtureContractID(i + 1)
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.UpsertContract(ctx, ContractRow{ID: id, Kind: "sac", UpdatedLedger: at}); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.SetVersion(ctx, Version{ContractID: id, FromLedger: at}); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// A page of 2 would end with one of ledger 20's three rows; resuming
	// after 20 would then lose the other two. The page stops at 10 instead.
	page, err := s.VersionChangesFiltered(ctx, 0, 2, UpgradeFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(page) != 1 || page[0].Ledger != 10 {
		t.Fatalf("first page = %+v, want only ledger 10", page)
	}
	page, err = s.VersionChangesFiltered(ctx, 10, 3, UpgradeFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(page) != 3 {
		t.Fatalf("second page has %d rows, want all 3 of ledger 20", len(page))
	}
	// One ledger larger than the page is returned as is, so the stream
	// still advances.
	page, err = s.VersionChangesFiltered(ctx, 10, 2, UpgradeFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(page) != 2 || page[0].Ledger != 20 {
		t.Fatalf("oversized ledger page = %+v, want 2 rows of ledger 20", page)
	}
	if _, err := s.VersionChangesFiltered(ctx, 0, 10001, UpgradeFilter{}); !errors.Is(err, ErrBadQuery) {
		t.Fatalf("limit above cap: err = %v, want ErrBadQuery", err)
	}
}
