package store

import (
	"context"
	"strings"
	"testing"
)

const (
	consA   = "CAAQCAIBAEAQCAIBAEAQCAIBAEAQCAIBAEAQCAIBAEAQCAIBAEAQC526"
	consB   = "CABAEAQCAIBAEAQCAIBAEAQCAIBAEAQCAIBAEAQCAIBAEAQCAIBAFKMB"
	consOwn = "CABQGAYDAMBQGAYDAMBQGAYDAMBQGAYDAMBQGAYDAMBQGAYDAMBQHXJV"
)

func consHash(c byte) string { return strings.Repeat(string(c), 64) }

func checksByName(t *testing.T, s *Store, rulesets map[int]string) map[string]ConsistencyCheck {
	t.Helper()
	got, err := s.CheckConsistency(context.Background(), rulesets)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]ConsistencyCheck{}
	for _, c := range got {
		out[c.Name] = c
	}
	if len(out) != 5 {
		t.Fatalf("got %d checks, want 5: %+v", len(out), got)
	}
	return out
}

// TestCheckConsistencyPassesOnEmptyDatabase checks that a fresh database has
// no inconsistency, so a failure below can only come from the planted row.
func TestCheckConsistencyPassesOnEmptyDatabase(t *testing.T) {
	s := openTestStore(t)
	for name, c := range checksByName(t, s, map[int]string{41: "sep41-v0.5.2"}) {
		if c.Status != consistencyPass || c.Count != 0 {
			t.Errorf("%s on an empty database: %+v", name, c)
		}
	}
}

// TestCheckConsistencyDetectsEachViolation plants one inconsistency per check
// with raw SQL, bypassing the Go write path, and asserts that exactly that
// check fails with the planted count.
func TestCheckConsistencyDetectsEachViolation(t *testing.T) {
	rulesets := map[int]string{41: "sep41-v0.5.2"}
	cases := []struct {
		check string
		sql   []string
		want  int
	}{
		{"contracts-without-wasm", []string{
			`INSERT INTO contracts (contract_id, kind, current_wasm_hash) VALUES ('` + consA + `', 'wasm', '` + consHash('a') + `')`,
		}, 1},
		{"claims-for-unknown-hashes", []string{
			`INSERT INTO wasm_claims (wasm_hash, sep, source, raw_token) VALUES ('` + consHash('b') + `', 41, 'sep47-meta', '41')`,
			`INSERT INTO wasm_claims (wasm_hash, sep, source, raw_token) VALUES ('` + consHash('c') + `', 41, 'sep47-meta', '41')`,
		}, 2},
		{"matches-with-unknown-ruleset", []string{
			`INSERT INTO wasm (hash, parse_status, parser_version) VALUES ('` + consHash('d') + `', 'ok', '1')`,
			`INSERT INTO interface_matches (wasm_hash, sep, ruleset_version, status, ok_count, missing_json, mismatched_json, matched_variants_json, computed_at)
			 VALUES ('` + consHash('d') + `', 41, 'sep41-v0.0.1', 'match', 10, '[]', '[]', '{}', '2026-12-22T00:00:00Z')`,
		}, 1},
		{"wasm-refs-without-exec-ref", []string{
			`INSERT INTO contracts (contract_id, kind, exec_ref_owner, exec_ref_tag) VALUES ('` + consA + `', 'wasm_ref', '` + consOwn + `', 'main')`,
		}, 1},
		{"overlapping-version-ranges", []string{
			`INSERT INTO contracts (contract_id, kind) VALUES ('` + consB + `', 'wasm')`,
			`INSERT INTO contract_versions (contract_id, from_ledger, to_ledger) VALUES ('` + consB + `', 100, 200)`,
			`INSERT INTO contract_versions (contract_id, from_ledger, to_ledger) VALUES ('` + consB + `', 150, 250)`,
		}, 1},
	}
	for _, tc := range cases {
		t.Run(tc.check, func(t *testing.T) {
			s := openTestStore(t)
			for _, q := range tc.sql {
				if _, err := s.DB.Exec(q); err != nil {
					t.Fatalf("plant %q: %v", q, err)
				}
			}
			for name, c := range checksByName(t, s, rulesets) {
				if name == tc.check {
					if c.Status != consistencyFail || c.Count != tc.want || c.Fix == "" {
						t.Errorf("%s: got %+v, want fail with count %d and a fix", name, c, tc.want)
					}
					if !strings.Contains(c.Detail, "inconsistent row") {
						t.Errorf("%s: detail %q does not name the failure", name, c.Detail)
					}
					continue
				}
				if c.Status != consistencyPass {
					t.Errorf("%s failed although only %s was planted: %+v", name, tc.check, c)
				}
			}
		})
	}
}

// TestCheckConsistencyNoRulesLoaded checks the documented edge: with no
// ruleset loaded, every interface_matches row counts as inconsistent.
func TestCheckConsistencyNoRulesLoaded(t *testing.T) {
	s := openTestStore(t)
	for _, q := range []string{
		`INSERT INTO wasm (hash, parse_status, parser_version) VALUES ('` + consHash('e') + `', 'ok', '1')`,
		`INSERT INTO interface_matches (wasm_hash, sep, ruleset_version, status, ok_count, missing_json, mismatched_json, matched_variants_json, computed_at)
		 VALUES ('` + consHash('e') + `', 41, 'sep41-v0.5.2', 'match', 10, '[]', '[]', '{}', '2026-12-22T00:00:00Z')`,
	} {
		if _, err := s.DB.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if c := checksByName(t, s, nil)["matches-with-unknown-ruleset"]; c.Count != 1 || c.Status != consistencyFail {
		t.Fatalf("no rules loaded: %+v, want 1 inconsistent row", c)
	}
	if c := checksByName(t, s, map[int]string{41: "sep41-v0.5.2"})["matches-with-unknown-ruleset"]; c.Count != 0 {
		t.Fatalf("matching ruleset loaded: %+v, want pass", c)
	}
}
