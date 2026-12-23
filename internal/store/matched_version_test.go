package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// The matched_version filter on the inferred tier (#276).

type matchedVersionFixture struct {
	muxed, legacy, partial, unfilled, stale string
}

// matchedVersionStore writes five Wasm contracts whose SEP-41 verdicts
// under the current ruleset are: a match implementing v0.5.2, a match
// implementing v0.3.0, a partial verdict that still carries v0.3.0, a match
// whose version was never filled in (a row from before migration 0010),
// and one whose only v0.5.2 match is under an older ruleset.
func matchedVersionStore(t *testing.T) (*Store, matchedVersionFixture) {
	t.Helper()
	f := matchedVersionFixture{
		muxed: strkeyContract(t, 1), legacy: strkeyContract(t, 2), partial: strkeyContract(t, 3),
		unfilled: strkeyContract(t, 4), stale: strkeyContract(t, 5),
	}
	s, path := openTest(t)
	ctx := context.Background()
	tx, err := s.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i, c := range []struct {
		id, ruleset, status, version string
	}{
		{f.muxed, fixtureRuleset, "match", "sep41-v0.5.2"},
		{f.legacy, fixtureRuleset, "match", "sep41-v0.3.0"},
		{f.partial, fixtureRuleset, "partial", "sep41-v0.3.0"},
		{f.unfilled, fixtureRuleset, "match", ""},
		{f.stale, "sep41-v0.5.1", "match", "sep41-v0.5.2"},
	} {
		hash := fmt.Sprintf("%064x", i+1)
		if err := tx.UpsertWasm(ctx, WasmRow{Hash: hash, HasSpec: true, MetaJSON: "[]", ParseStatus: "ok", ParserVersion: "1"}); err != nil {
			t.Fatal(err)
		}
		if err := tx.UpsertMatch(ctx, MatchRow{Hash: hash, SEP: 41, RulesetVersion: c.ruleset, Status: c.status, OKCount: 10,
			MissingJSON: "[]", MismatchedJSON: "[]", MatchedVariantsJSON: "{}", ComputedAt: "2026-12-01T00:00:00Z", MatchedVersion: c.version}); err != nil {
			t.Fatal(err)
		}
		if err := tx.UpsertContract(ctx, ContractRow{ID: c.id, Kind: "wasm", CurrentWasmHash: hash, UpdatedLedger: 100}); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.SetLastLedger(ctx, 100); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	ro, err := Open(ctx, path, Options{Passphrase: testnet, ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ro.Close() })
	return ro, f
}

func TestContractsFilterByMatchedVersion(t *testing.T) {
	s, f := matchedVersionStore(t)
	ctx := context.Background()

	for _, tt := range []struct {
		name   string
		filter Filter
		want   []string
	}{
		{"v0.5.2 with the tier defaulted to inferred", Filter{MatchedVersion: "sep41-v0.5.2"}, []string{f.muxed}},
		{"v0.3.0 keeps only the current match", Filter{MatchedVersion: "sep41-v0.3.0"}, []string{f.legacy}},
		{"implements=41 and the tier named agree", Filter{Tier: "inferred", Implements: []int{41}, MatchedVersion: "sep41-v0.3.0"}, []string{f.legacy}},
		{"a version no verdict carries is an empty page", Filter{MatchedVersion: "sep41-v0.1.0"}, []string{}},
		{"without the filter the tier lists every current match", Filter{Tier: "inferred"}, []string{f.muxed, f.legacy, f.unfilled}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tt.filter.Limit = 50
			tt.filter.Rulesets = fixtureRulesets
			if tt.filter.MatchedVersion != "" {
				tt.filter.MatchedVersionSEP = 41
			}
			page, err := s.Contracts(ctx, tt.filter)
			if err != nil {
				t.Fatalf("Contracts: %v", err)
			}
			if got := contractIDs(page); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("contracts = %v, want %v", got, tt.want)
			}
			if page.Tier != "inferred" || !reflect.DeepEqual(page.RulesetVersions, fixtureRulesets) {
				t.Errorf("tier %q with rulesets %v, want inferred with %v", page.Tier, page.RulesetVersions, fixtureRulesets)
			}
		})
	}

	for _, tt := range []struct {
		name, mention string
		filter        Filter
	}{
		{"the declared tier", "inferred tier", Filter{Tier: "declared", MatchedVersion: "sep41-v0.5.2", MatchedVersionSEP: 41}},
		{"the protocol tier", "inferred tier", Filter{Tier: "protocol", MatchedVersion: "sep41-v0.5.2", MatchedVersionSEP: 41}},
		{"the verified tier", "inferred tier", Filter{Tier: "verified", MatchedVersion: "sep41-v0.5.2", MatchedVersionSEP: 41}},
		{"combined with sac_asset", "cannot be combined", Filter{SACAsset: "native", MatchedVersion: "sep41-v0.5.2", MatchedVersionSEP: 41}},
		{"no SEP", "no loaded rule file", Filter{MatchedVersion: "sep41-v0.5.2"}},
		{"a SEP with no loaded rule file", "no loaded rule file", Filter{MatchedVersion: "sep40-v0.1.0", MatchedVersionSEP: 40}},
		{"an overlong version", "no loaded rule file", Filter{MatchedVersion: strings.Repeat("v", 65), MatchedVersionSEP: 41}},
	} {
		t.Run(tt.name+" is a bad query", func(t *testing.T) {
			tt.filter.Limit = 50
			tt.filter.Rulesets = fixtureRulesets
			_, err := s.Contracts(ctx, tt.filter)
			if !errors.Is(err, ErrBadQuery) || !strings.Contains(err.Error(), tt.mention) {
				t.Errorf("error = %v, want ErrBadQuery mentioning %q", err, tt.mention)
			}
		})
	}
}

// TestUpsertMatchReplacesMatchedVersion pins that the stored version is
// derived data: a rewrite without one clears it rather than keeping a value
// the new verdict did not compute.
func TestUpsertMatchReplacesMatchedVersion(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()
	hash := strings.Repeat("a", 64)
	row := MatchRow{Hash: hash, SEP: 41, RulesetVersion: fixtureRuleset, Status: "match", OKCount: 10,
		MissingJSON: "[]", MismatchedJSON: "[]", MatchedVariantsJSON: "{}", ComputedAt: "2026-12-01T00:00:00Z"}
	read := func() string {
		t.Helper()
		var v *string
		if err := s.DB.QueryRow(`SELECT matched_version FROM interface_matches WHERE wasm_hash = ?`, hash).Scan(&v); err != nil {
			t.Fatal(err)
		}
		if v == nil {
			return "NULL"
		}
		return *v
	}
	for _, step := range []struct{ version, want string }{
		{"sep41-v0.5.2", "sep41-v0.5.2"},
		{"sep41-v0.3.0", "sep41-v0.3.0"},
		{"", "NULL"},
	} {
		tx, err := s.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		row.MatchedVersion = step.version
		if err := tx.UpsertMatch(ctx, row); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		if got := read(); got != step.want {
			t.Errorf("after writing %q: matched_version = %s, want %s", step.version, got, step.want)
		}
	}

	tx, err := s.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := tx.SetMatchedVersion(ctx, hash, 41, fixtureRuleset, "sep41-v0.5.2"); err != nil || !ok {
		t.Fatalf("SetMatchedVersion on a stored verdict = %v, %v; want true", ok, err)
	}
	if ok, err := tx.SetMatchedVersion(ctx, hash, 41, "sep41-v0.0.1", "sep41-v0.5.2"); err != nil || ok {
		t.Fatalf("SetMatchedVersion with no verdict = %v, %v; want false", ok, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := read(); got != "sep41-v0.5.2" {
		t.Errorf("after SetMatchedVersion: %s, want sep41-v0.5.2", got)
	}
}
