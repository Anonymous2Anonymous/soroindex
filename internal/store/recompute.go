package store

import (
	"context"
	"database/sql"
	"fmt"
)

// StaleWasm is a Wasm with no interface_matches row for a ruleset version.
type StaleWasm struct {
	Hash          string
	HasSpec       bool
	FunctionsJSON string // "" when NULL
	ParseStatus   string
}

// StaleForRuleset lists every Wasm lacking a match row for (sep,
// rulesetVersion), in hash order.
func (s *Store) StaleForRuleset(ctx context.Context, sep int, rulesetVersion string) ([]StaleWasm, error) {
	rows, err := s.DB.QueryContext(ctx, `
SELECT w.hash, w.has_spec, w.functions_json, w.parse_status FROM wasm w
WHERE NOT EXISTS (SELECT 1 FROM interface_matches im WHERE im.wasm_hash = w.hash AND im.sep = ? AND im.ruleset_version = ?)
ORDER BY w.hash`, sep, rulesetVersion)
	if err != nil {
		return nil, fmt.Errorf("stale wasm: %w", err)
	}
	defer func() { _ = rows.Close() }() // read-only cursor
	var out []StaleWasm
	for rows.Next() {
		var w StaleWasm
		var fns sql.NullString
		if err := rows.Scan(&w.Hash, &w.HasSpec, &fns, &w.ParseStatus); err != nil {
			return nil, fmt.Errorf("stale wasm: %w", err)
		}
		w.FunctionsJSON = fns.String
		out = append(out, w)
	}
	return out, rows.Err()
}

// VersionedMatch is one verdict whose matched_version --recompute checks:
// the Wasm's stored signatures and the version stored with the verdict.
type VersionedMatch struct {
	Hash           string
	FunctionsJSON  string
	MatchedVersion string // "" for NULL
}

// MatchesForVersions lists every verdict under one ruleset version that
// can carry a matched_version: any status but no_spec, for a Wasm with
// stored signatures. --recompute resolves each again, which fills rows
// written before migration 0010 and corrects rows after a release adds a
// historical rule file without changing the current one.
func (s *Store) MatchesForVersions(ctx context.Context, sep int, rulesetVersion string) ([]VersionedMatch, error) {
	rows, err := s.DB.QueryContext(ctx, `
SELECT im.wasm_hash, w.functions_json, im.matched_version FROM interface_matches im JOIN wasm w ON w.hash = im.wasm_hash
WHERE im.sep = ? AND im.ruleset_version = ? AND im.status <> 'no_spec' AND w.functions_json IS NOT NULL
ORDER BY im.wasm_hash`, sep, rulesetVersion)
	if err != nil {
		return nil, fmt.Errorf("versioned matches: %w", err)
	}
	defer func() { _ = rows.Close() }() // read-only cursor
	var out []VersionedMatch
	for rows.Next() {
		var m VersionedMatch
		var version sql.NullString
		if err := rows.Scan(&m.Hash, &m.FunctionsJSON, &version); err != nil {
			return nil, fmt.Errorf("versioned matches: %w", err)
		}
		m.MatchedVersion = version.String
		out = append(out, m)
	}
	return out, rows.Err()
}
