package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/Soroban-CII/soroindex/pkg/sepmeta"
	"github.com/stellar/go-stellar-sdk/strkey"
)

// Filter selects current contracts with distinct AND and OR SEP predicates.
type Filter struct {
	Implements    []int
	ImplementsAny []int
	Tier          string
	Kind          string
	Archived      *bool  // nil = only live (archived=0), true = only archived, false = only live
	ExecRefOwner  string // filter by CAP-85 executable reference owner contract ID
	Limit         int
	Cursor        string
	// Rulesets pins inferred results to the loaded rules, not obsolete versions.
	Rulesets map[int]string
	// ExpiringBefore, when non-nil, restricts results to contracts whose
	// live_until_ledger is less than this value (i.e. archived before that ledger).
	ExpiringBefore *uint32
	// SACAsset keeps only Stellar Asset Contracts for one asset: "native" or
	// "CODE:ISSUER", as ParseSACAsset accepts it. SACs exist only in the
	// protocol tier, so an empty Tier becomes "protocol" and any other tier
	// is a bad query rather than an empty page.
	SACAsset string
	// MatchedVersion keeps contracts whose current Wasm matches SEP
	// MatchedVersionSEP under the loaded rule file (Rulesets) and whose
	// newest implemented version of that SEP, stored in
	// interface_matches.matched_version, is this ruleset_version. The
	// caller checks the version against the rule files it loaded; the store
	// reads none. It narrows the inferred tier, which an empty Tier becomes.
	MatchedVersion    string
	MatchedVersionSEP int
}

// maxRulesetVersionLen bounds MatchedVersion before it reaches SQL. Shipped
// ruleset versions such as sep56-v0.1.2-r1 are far shorter.
const maxRulesetVersionLen = 64

// ContractSummary is the current executable of one contract.
type ContractSummary struct {
	ID       string     `json:"contract_id"`
	Kind     string     `json:"kind"`
	WasmHash *string    `json:"wasm_hash"`
	ExecRef  *Reference `json:"exec_ref"`
	Archived bool       `json:"archived"`
}

// Reference identifies the CAP-85 executable owner and tag.
type Reference struct {
	Owner string `json:"owner"`
	Tag   string `json:"tag"`
}

// Page uses an opaque cursor to continue after the last returned contract.
type Page struct {
	Contracts       []ContractSummary `json:"contracts"`
	NextCursor      *string           `json:"next_cursor"`
	ParserVersion   string            `json:"parser_version"`
	Tier            string            `json:"tier"`
	RulesetVersions map[int]string    `json:"ruleset_versions,omitempty"`
}

// ErrBadQuery identifies invalid public query input without exposing SQL errors.
var ErrBadQuery = errors.New("invalid query")

// ValidateContractID requires a full C... strkey before querying the database.
func ValidateContractID(id string) error {
	b, err := strkey.Decode(strkey.VersionByteContract, id)
	if err != nil || len(b) != 32 {
		return fmt.Errorf("%w: invalid contract ID", ErrBadQuery)
	}
	return nil
}

// maxSACAssetLen is the longest valid sac_asset: a 12-character code, a
// colon and a 56-character account strkey.
const maxSACAssetLen = 12 + 1 + 56

// ParseSACAsset checks a Stellar Asset Contract's asset before any query:
// "native", or CODE:ISSUER with a 1-12 character code of ASCII letters and
// digits and an issuer that decodes as a G... account strkey. That is the
// form the protocol writes in a SAC's METADATA name, which the index
// stores in contracts.sac_asset. Matching is exact: asset codes are case
// sensitive, so nothing is normalized.
func ParseSACAsset(s string) (string, error) {
	if s == "native" {
		return s, nil
	}
	bad := fmt.Errorf("%w: sac_asset must be native or CODE:ISSUER", ErrBadQuery)
	if len(s) > maxSACAssetLen {
		return "", bad
	}
	code, issuer, ok := strings.Cut(s, ":")
	if !ok || len(code) < 1 || len(code) > 12 {
		return "", bad
	}
	for i := 0; i < len(code); i++ {
		c := code[i]
		if (c < '0' || c > '9') && (c < 'A' || c > 'Z') && (c < 'a' || c > 'z') {
			return "", bad
		}
	}
	if raw, err := strkey.Decode(strkey.VersionByteAccountID, issuer); err != nil || len(raw) != 32 {
		return "", bad
	}
	return s, nil
}

// ParseSEPs accepts a comma list of positive decimal SEP numbers.
func ParseSEPs(s string) ([]int, error) {
	out := []int{}
	seen := map[int]bool{}
	if s == "" {
		return out, nil
	}
	if len(s) > 4096 {
		return nil, ErrBadQuery
	}
	for _, part := range strings.Split(s, ",") {
		n, err := strconv.Atoi(part)
		if err != nil || n <= 0 || n > 999999 || strconv.Itoa(n) != part {
			return nil, fmt.Errorf("%w: invalid SEP list", ErrBadQuery)
		}
		if !seen[n] {
			out = append(out, n)
			seen[n] = true
		}
	}
	if len(out) > 100 {
		return nil, ErrBadQuery
	}
	return out, nil
}

// tiers and kinds are the values Contracts accepts for Filter.Tier and
// Filter.Kind. Shell completion lists the same slices through Tiers and Kinds,
// so it offers exactly what a query validates.
var (
	tiers = []string{"declared", "inferred", "verified", "protocol"}
	kinds = []string{"wasm", "wasm_ref", "sac"}
)

// Tiers returns the trust tiers a contract query accepts. The slice is a
// copy, so callers cannot change what Contracts validates against.
func Tiers() []string { return slices.Clone(tiers) }

// Kinds returns the contract kinds a contract query accepts. The slice is a
// copy, so callers cannot change what Contracts validates against.
func Kinds() []string { return slices.Clone(kinds) }

// Contracts queries live current contracts. Historical and stale verifications
// never satisfy filters, and protocol SACs never satisfy the declared tier.
func (s *Store) Contracts(ctx context.Context, f Filter) (Page, error) {
	page := Page{Contracts: []ContractSummary{}, ParserVersion: sepmeta.ParserVersion}
	if len(f.Implements) > 100 || len(f.ImplementsAny) > 100 {
		return page, ErrBadQuery
	}
	if f.SACAsset != "" && f.MatchedVersion != "" {
		// One needs the protocol tier and the other the inferred tier.
		return page, fmt.Errorf("%w: sac_asset and matched_version cannot be combined", ErrBadQuery)
	}
	if f.Tier == "" {
		f.Tier = "declared"
		switch {
		case f.SACAsset != "":
			// Only the protocol tier holds SACs; the filter names it.
			f.Tier = "protocol"
		case f.MatchedVersion != "":
			// A matched version is evidence from the matcher.
			f.Tier = "inferred"
		}
	}
	page.Tier = f.Tier
	if f.Tier == "inferred" {
		page.RulesetVersions = f.Rulesets
	}
	if f.Limit == 0 {
		f.Limit = 50
	}
	if f.Limit < 1 || f.Limit > 500 {
		return page, ErrBadQuery
	}
	if !slices.Contains(tiers, f.Tier) {
		return page, ErrBadQuery
	}
	if f.Kind != "" && !slices.Contains(kinds, f.Kind) {
		return page, ErrBadQuery
	}
	if f.ExecRefOwner != "" {
		if err := ValidateContractID(f.ExecRefOwner); err != nil {
			return page, ErrBadQuery
		}
	}
	if f.SACAsset != "" {
		if _, err := ParseSACAsset(f.SACAsset); err != nil {
			return page, err
		}
		if f.Tier != "protocol" {
			return page, fmt.Errorf("%w: sac_asset applies to the protocol tier only", ErrBadQuery)
		}
	}
	if f.MatchedVersion != "" {
		if f.Tier != "inferred" {
			return page, fmt.Errorf("%w: matched_version applies to the inferred tier only", ErrBadQuery)
		}
		if len(f.MatchedVersion) > maxRulesetVersionLen || f.MatchedVersionSEP < 1 || f.Rulesets[f.MatchedVersionSEP] == "" {
			return page, fmt.Errorf("%w: matched_version names no loaded rule file", ErrBadQuery)
		}
	}
	after := ""
	if f.Cursor != "" {
		var err error
		if after, err = decodeContractCursor(f.Cursor, f.Rulesets); err != nil {
			return page, err
		}
	}
	where := []string{"c.contract_id > ?"}
	args := []any{after}
	// Handle archived filter: nil/false = live only (archived=0), true = archived only (archived=1)
	if f.Archived == nil || !*f.Archived {
		where = append(where, "c.archived = 0")
	} else {
		where = append(where, "c.archived = 1")
	}
	if f.Kind != "" {
		where = append(where, "c.kind = ?")
		args = append(args, f.Kind)
	}
	if f.ExecRefOwner != "" {
		where = append(where, "c.exec_ref_owner = ?")
		args = append(args, f.ExecRefOwner)
	}
	if f.ExpiringBefore != nil {
		where = append(where, "c.live_until_ledger IS NOT NULL AND c.live_until_ledger < ?")
		args = append(args, *f.ExpiringBefore)
	}
	if f.SACAsset != "" {
		where = append(where, "c.sac_asset = ?")
		args = append(args, f.SACAsset)
	}
	if f.MatchedVersion != "" {
		// The current verdict must be a match and carry the version: a row
		// under an older ruleset, or one whose version was never filled in
		// (NULL before `sync --recompute` after migration 0010), matches
		// nothing, which claims less.
		where = append(where, "EXISTS (SELECT 1 FROM interface_matches mv WHERE mv.wasm_hash = c.current_wasm_hash AND mv.sep = ? AND mv.ruleset_version = ? AND mv.status = 'match' AND mv.matched_version = ?)")
		args = append(args, f.MatchedVersionSEP, f.Rulesets[f.MatchedVersionSEP], f.MatchedVersion)
	}
	predicate := func(sep int) (string, []any, error) {
		if sep < 0 || sep > 999999 {
			return "", nil, ErrBadQuery
		}
		switch f.Tier {
		case "protocol":
			if sep != 0 && sep != 41 {
				return "0", nil, nil
			}
			return "c.kind = 'sac'", nil, nil
		case "declared":
			q := `c.kind <> 'sac' AND EXISTS (SELECT 1 FROM wasm_claims wc WHERE wc.wasm_hash = c.current_wasm_hash`
			a := []any{}
			if sep != 0 {
				q += ` AND wc.sep = ?`
				a = append(a, sep)
			}
			return q + `)`, a, nil
		case "inferred":
			// Rulesets are bound as JSON, including an empty set when no rule exists.
			versions, err := json.Marshal(f.Rulesets)
			if err != nil {
				return "", nil, err
			}
			q := `c.kind <> 'sac' AND EXISTS (SELECT 1 FROM interface_matches im WHERE im.wasm_hash = c.current_wasm_hash AND im.status = 'match' AND im.ruleset_version = json_extract(?, '$.' || im.sep)`
			a := []any{string(versions)}
			if sep != 0 {
				q += ` AND im.sep = ?`
				a = append(a, sep)
			}
			return q + `)`, a, nil
		default:
			q := `c.kind <> 'sac' AND EXISTS (SELECT 1 FROM verifications v WHERE v.contract_id = c.contract_id AND v.wasm_hash = c.current_wasm_hash AND v.passed = 1 AND v.verdict = 'pass' AND EXISTS (SELECT 1 FROM wasm_claims wc WHERE wc.wasm_hash = v.wasm_hash AND wc.sep = v.sep) AND NOT EXISTS (SELECT 1 FROM verifications newer WHERE newer.contract_id = v.contract_id AND newer.wasm_hash = v.wasm_hash AND newer.sep = v.sep AND newer.run_at > v.run_at)`
			a := []any{}
			if sep != 0 {
				q += ` AND v.sep = ?`
				a = append(a, sep)
			}
			return q + `)`, a, nil
		}
	}
	for _, sep := range f.Implements {
		if sep <= 0 {
			return page, ErrBadQuery
		}
		q, a, err := predicate(sep)
		if err != nil {
			return page, err
		}
		where = append(where, "("+q+")")
		args = append(args, a...)
	}
	if len(f.ImplementsAny) > 0 {
		qs := []string{}
		for _, sep := range f.ImplementsAny {
			if sep <= 0 {
				return page, ErrBadQuery
			}
			q, a, err := predicate(sep)
			if err != nil {
				return page, err
			}
			qs = append(qs, "("+q+")")
			args = append(args, a...)
		}
		where = append(where, "("+strings.Join(qs, " OR ")+")")
	}
	if len(f.Implements) == 0 && len(f.ImplementsAny) == 0 {
		q, a, err := predicate(0)
		if err != nil {
			return page, err
		}
		where = append(where, "("+q+")")
		args = append(args, a...)
	}
	args = append(args, f.Limit+1)
	// SQL fragments above are fixed predicates; every public value is bound.
	rows, err := s.DB.QueryContext(ctx, `SELECT c.contract_id,c.kind,c.current_wasm_hash,c.exec_ref_owner,c.exec_ref_tag,c.archived FROM contracts c WHERE `+strings.Join(where, " AND ")+` ORDER BY c.contract_id LIMIT ?`, args...) // #nosec G202 -- fixed fragments, bound data
	if err != nil {
		return page, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var c ContractSummary
		var owner, tag sql.NullString
		if err := rows.Scan(&c.ID, &c.Kind, &c.WasmHash, &owner, &tag, &c.Archived); err != nil {
			return page, err
		}
		if c.Kind == "wasm_ref" {
			c.ExecRef = &Reference{owner.String, tag.String}
		}
		page.Contracts = append(page.Contracts, c)
	}
	if err := rows.Err(); err != nil {
		return page, err
	}
	if len(page.Contracts) > f.Limit {
		page.Contracts = page.Contracts[:f.Limit]
		cursor := encodeContractCursor(page.Contracts[f.Limit-1].ID, f.Rulesets)
		page.NextCursor = &cursor
	}
	return page, nil
}

// MaxLookupIDs caps one bulk lookup. A wallet holding more tokens pages
// through them in several requests.
const MaxLookupIDs = 100

// Lookup is the bulk answer for a list of contract IDs. Found contracts keep
// the requested order and the ContractSummary shape of /v1/contracts. IDs the
// index does not know are listed in NotFound, never dropped. Archived
// contracts are returned with archived set, because a caller asking about a
// specific contract should learn it is archived rather than that it is unknown.
type Lookup struct {
	Contracts     []ContractSummary `json:"contracts"`
	NotFound      []string          `json:"not_found"`
	ParserVersion string            `json:"parser_version"`
	AsOfLedger    uint32            `json:"as_of_ledger"`
}

// ParseContractIDs splits a comma list and validates every entry as a contract
// strkey before anything is queried. Duplicates collapse to their first
// position. The error names the 1-based position of the first invalid entry.
func ParseContractIDs(s string) ([]string, error) {
	if s == "" {
		return nil, fmt.Errorf("%w: ids is empty", ErrBadQuery)
	}
	parts := strings.Split(s, ",")
	if len(parts) > MaxLookupIDs {
		return nil, fmt.Errorf("%w: at most %d ids per request", ErrBadQuery, MaxLookupIDs)
	}
	out := make([]string, 0, len(parts))
	seen := map[string]bool{}
	for i, id := range parts {
		if ValidateContractID(id) != nil {
			return nil, fmt.Errorf("%w: ids entry %d is not a contract ID", ErrBadQuery, i+1)
		}
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out, nil
}

// LookupContracts reads the summaries of ids in one snapshot. Callers pass
// IDs from ParseContractIDs; they are validated again here so the store never
// queries with an unchecked value.
func (s *Store) LookupContracts(ctx context.Context, ids []string) (Lookup, error) {
	l := Lookup{Contracts: []ContractSummary{}, NotFound: []string{}, ParserVersion: sepmeta.ParserVersion}
	if len(ids) == 0 || len(ids) > MaxLookupIDs {
		return l, ErrBadQuery
	}
	for _, id := range ids {
		if err := ValidateContractID(id); err != nil {
			return l, err
		}
	}
	list, err := json.Marshal(ids)
	if err != nil {
		return l, err
	}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return l, err
	}
	defer func() { _ = tx.Rollback() }()
	if l.AsOfLedger, err = readLedger(ctx, tx); err != nil {
		return l, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT c.contract_id,c.kind,c.current_wasm_hash,c.exec_ref_owner,c.exec_ref_tag,c.archived
		FROM contracts c WHERE c.contract_id IN (SELECT value FROM json_each(?))`, string(list))
	if err != nil {
		return l, err
	}
	found := map[string]ContractSummary{}
	for rows.Next() {
		var c ContractSummary
		var owner, tag sql.NullString
		if err = rows.Scan(&c.ID, &c.Kind, &c.WasmHash, &owner, &tag, &c.Archived); err != nil {
			break
		}
		if c.Kind == "wasm_ref" {
			c.ExecRef = &Reference{owner.String, tag.String}
		}
		found[c.ID] = c
	}
	if err == nil {
		err = rows.Err()
	}
	_ = rows.Close()
	if err != nil {
		return l, err
	}
	for _, id := range ids {
		if c, ok := found[id]; ok {
			l.Contracts = append(l.Contracts, c)
		} else {
			l.NotFound = append(l.NotFound, id)
		}
	}
	return l, tx.Commit()
}

// VersionChange represents a contract version upgrade event for SSE streaming.
type VersionChange struct {
	ContractID   string     `json:"contract_id"`
	PreviousHash *string    `json:"previous_wasm_hash"`
	NewHash      *string    `json:"new_wasm_hash"`
	Ledger       uint32     `json:"ledger"`
	Kind         string     `json:"kind"`
	ExecRef      *Reference `json:"exec_ref"`
}

// UpgradeFilter narrows VersionChangesFiltered. The zero value matches every
// change. Fields combine with AND.
type UpgradeFilter struct {
	// ContractIDs keeps only changes to these contracts. Callers pass IDs
	// validated by ParseContractIDs; they are validated again here.
	ContractIDs []string
	// SEPs keeps only changes that alter, for at least one listed SEP,
	// whether the code declares it or the code's inferred status under
	// Rulesets. A contract's first version counts as a change from
	// nothing, so creating a contract that declares the SEP matches.
	SEPs []int
	// Rulesets maps SEP to the loaded ruleset_version, so the inferred
	// comparison reads the rows the API serves elsewhere, never a stale
	// ruleset's.
	Rulesets map[int]string
}

// VersionChanges returns all contract version changes (upgrades) with
// from_ledger > after, ordered by ledger. This is used for SSE streaming.
// A bounded window is enforced to limit replay size.
func (s *Store) VersionChanges(ctx context.Context, after uint32, limit int) ([]VersionChange, error) {
	return s.VersionChangesFiltered(ctx, after, limit, UpgradeFilter{})
}

// VersionChangesFiltered is VersionChanges narrowed by f. The stream's event
// ID is the ledger, so a client resumes with "after this ledger"; a page
// therefore never ends partway through a ledger. When limit cuts a ledger,
// its rows are left for the next call, unless that ledger alone fills the
// page, in which case the page is returned whole rather than never
// advancing.
func (s *Store) VersionChangesFiltered(ctx context.Context, after uint32, limit int, f UpgradeFilter) ([]VersionChange, error) {
	if limit == 0 {
		limit = 1000
	}
	if limit < 1 || limit > 10000 {
		return nil, ErrBadQuery
	}
	if len(f.ContractIDs) > MaxLookupIDs || len(f.SEPs) > 100 {
		return nil, ErrBadQuery
	}
	for _, id := range f.ContractIDs {
		if ValidateContractID(id) != nil {
			return nil, ErrBadQuery
		}
	}
	ids, err := json.Marshal(f.ContractIDs)
	if err != nil {
		return nil, err
	}
	seps, err := json.Marshal(f.SEPs)
	if err != nil {
		return nil, err
	}
	rulesets := f.Rulesets
	if rulesets == nil {
		rulesets = map[int]string{}
	}
	versions, err := json.Marshal(rulesets)
	if err != nil {
		return nil, err
	}
	rows, err := s.DB.QueryContext(ctx, `
		SELECT cv.contract_id, cv.wasm_hash, cv.from_ledger, cv.to_ledger, cv.exec_ref_owner, cv.exec_ref_tag, c.kind,
		       prev.wasm_hash
		FROM contract_versions cv
		JOIN contracts c ON c.contract_id = cv.contract_id
		LEFT JOIN contract_versions prev
		       ON prev.contract_id = cv.contract_id AND prev.to_ledger = cv.from_ledger
		WHERE cv.from_ledger > ?
		  AND (? = 0 OR cv.contract_id IN (SELECT value FROM json_each(?)))
		  AND (? = 0 OR EXISTS (
		        SELECT 1 FROM json_each(?) s
		        WHERE EXISTS (SELECT 1 FROM wasm_claims wc WHERE wc.wasm_hash = cv.wasm_hash AND wc.sep = s.value)
		              <> EXISTS (SELECT 1 FROM wasm_claims wc WHERE wc.wasm_hash = prev.wasm_hash AND wc.sep = s.value)
		           OR (SELECT im.status FROM interface_matches im
		               WHERE im.wasm_hash = cv.wasm_hash AND im.sep = s.value AND im.ruleset_version = json_extract(?, '$.' || s.value))
		              IS NOT
		              (SELECT im.status FROM interface_matches im
		               WHERE im.wasm_hash = prev.wasm_hash AND im.sep = s.value AND im.ruleset_version = json_extract(?, '$.' || s.value))))
		ORDER BY cv.from_ledger, cv.contract_id
		LIMIT ?`, after, len(f.ContractIDs), string(ids), len(f.SEPs), string(seps), string(versions), string(versions), limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var changes []VersionChange
	for rows.Next() {
		var v VersionChange
		var hash, prev sql.NullString
		var from, to sql.NullInt64
		var owner, tag, kind sql.NullString
		if err := rows.Scan(&v.ContractID, &hash, &from, &to, &owner, &tag, &kind, &prev); err != nil {
			return nil, err
		}
		if hash.Valid {
			v.NewHash = &hash.String
		}
		if from.Valid {
			v.Ledger, err = toLedger(from.Int64)
			if err != nil {
				return nil, err
			}
		}
		if kind.Valid {
			v.Kind = kind.String
		}
		if owner.Valid && tag.Valid {
			v.ExecRef = &Reference{owner.String, tag.String}
		}

		// The replaced version is the row this one closed: its to_ledger is
		// this row's from_ledger. It is read by the join, not from earlier
		// rows of this result, so a client resuming after a ledger still
		// learns what the first upgrade it sees replaced.
		if prev.Valid {
			v.PreviousHash = &prev.String
		}

		changes = append(changes, v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return wholeLedgers(changes, limit), nil
}

// wholeLedgers drops the trailing rows of the last ledger when a full page
// may have cut that ledger short, so resuming after the last returned ledger
// loses nothing. A page that holds only one ledger is kept whole.
func wholeLedgers(changes []VersionChange, limit int) []VersionChange {
	if len(changes) < limit || len(changes) == 0 {
		return changes
	}
	last := changes[len(changes)-1].Ledger
	cut := len(changes)
	for cut > 0 && changes[cut-1].Ledger == last {
		cut--
	}
	if cut == 0 {
		return changes
	}
	return changes[:cut]
}
