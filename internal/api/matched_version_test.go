package api

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"github.com/Soroban-CII/soroindex/internal/store"
)

// The matched_version filter on /v1/contracts (#276).

// matchedVersionServer serves three Wasm contracts whose SEP-41 verdicts
// under the served ruleset ("current") are matches implementing v0.5.2 and
// v0.3.0, and a match whose version was never filled in.
func matchedVersionServer(t *testing.T) (*Server, []string) {
	t.Helper()
	muxed, legacy, unfilled := catalogID(t, 1), catalogID(t, 2), catalogID(t, 3)
	ro := apiStore(t, func(w *store.Store) {
		ctx := context.Background()
		tx, err := w.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for i, c := range []struct{ id, version string }{{muxed, "sep41-v0.5.2"}, {legacy, "sep41-v0.3.0"}, {unfilled, ""}} {
			hash := fmt.Sprintf("%064x", i+1)
			if err := tx.UpsertWasm(ctx, store.WasmRow{Hash: hash, HasSpec: true, MetaJSON: "[]", ParseStatus: "ok", ParserVersion: "1"}); err != nil {
				t.Fatal(err)
			}
			if err := tx.UpsertMatch(ctx, store.MatchRow{Hash: hash, SEP: 41, RulesetVersion: "current", Status: "match", OKCount: 10,
				MissingJSON: "[]", MismatchedJSON: "[]", MatchedVariantsJSON: "{}", ComputedAt: "2026-12-01T00:00:00Z", MatchedVersion: c.version}); err != nil {
				t.Fatal(err)
			}
			if err := tx.UpsertContract(ctx, store.ContractRow{ID: c.id, Kind: "wasm", CurrentWasmHash: hash, UpdatedLedger: 100}); err != nil {
				t.Fatal(err)
			}
		}
		if err := tx.SetLastLedger(ctx, 100); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	})
	s, err := New(Options{Store: ro, Network: "testnet", RPC: tip{sequence: 103}, Rulesets: map[int]string{41: "current"}})
	if err != nil {
		t.Fatal(err)
	}
	return s, []string{muxed, legacy, unfilled}
}

func TestContractsFilterByMatchedVersion(t *testing.T) {
	s, ids := matchedVersionServer(t)
	muxed, legacy := ids[0], ids[1]

	for _, tt := range []struct {
		name, query string
		want        []string
	}{
		{"tokens that accept MuxedAddress", "tier=inferred&implements=41&matched_version=sep41-v0.5.2", []string{muxed}},
		{"tokens that take Address", "tier=inferred&implements=41&matched_version=sep41-v0.3.0", []string{legacy}},
		{"the tier defaults to inferred", "matched_version=sep41-v0.3.0", []string{legacy}},
		{"a shipped version no verdict carries", "matched_version=sep41-v0.1.0", []string{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := serve(t, s, "/v1/contracts?"+tt.query)
			if w.Code != 200 {
				t.Fatalf("status = %d: %s", w.Code, w.Body.String())
			}
			var page store.Page
			if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
				t.Fatal(err)
			}
			got := make([]string, 0, len(page.Contracts))
			for _, c := range page.Contracts {
				got = append(got, c.ID)
			}
			if !reflect.DeepEqual(got, tt.want) || page.Tier != "inferred" {
				t.Errorf("contracts = %v in tier %q, want %v in inferred", got, page.Tier, tt.want)
			}
		})
	}

	for _, tt := range []struct {
		name, query, message string
	}{
		{"a version no rule file has", "matched_version=sep41-v9.9.9", "matched_version must be a SEP version this server has a rule file for, such as sep41-v0.5.2"},
		{"a SEP number alone", "matched_version=41", "matched_version must be a SEP version this server has a rule file for, such as sep41-v0.5.2"},
		{"another case", "matched_version=SEP41-v0.5.2", "matched_version must be a SEP version this server has a rule file for, such as sep41-v0.5.2"},
		{"the declared tier", "tier=declared&matched_version=sep41-v0.5.2", "matched_version applies to tier=inferred only"},
		{"the protocol tier", "tier=protocol&matched_version=sep41-v0.5.2", "matched_version applies to tier=inferred only"},
		{"combined with sac_asset", "sac_asset=native&matched_version=sep41-v0.5.2", "sac_asset and matched_version cannot be combined"},
		{"an empty value", "matched_version=", ""},
		{"a repeated value", "matched_version=sep41-v0.5.2&matched_version=sep41-v0.5.2", ""},
		{"combined with ids", "ids=" + muxed + "&matched_version=sep41-v0.5.2", "ids cannot be combined with other parameters"},
	} {
		t.Run(tt.name+" is a bad request", func(t *testing.T) {
			code, errCode, message := errorBody(t, s, "/v1/contracts?"+tt.query)
			if code != 400 || errCode != "bad_request" {
				t.Fatalf("status = %d %s, want 400 bad_request", code, errCode)
			}
			if tt.message != "" && message != tt.message {
				t.Errorf("message = %q, want %q", message, tt.message)
			}
		})
	}
}

// TestContractsCSVHonoursMatchedVersion checks the filter applies to a CSV
// listing too: negotiation changes the representation, never the rows.
func TestContractsCSVHonoursMatchedVersion(t *testing.T) {
	s, ids := matchedVersionServer(t)
	w := getAccept(t, s, "/v1/contracts?matched_version=sep41-v0.5.2", "text/csv")
	if w.Code != 200 {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}
	records := readCSV(t, w.Body.String())
	if len(records) != 2 || records[1][0] != ids[0] || records[1][6] != "inferred" {
		t.Errorf("CSV = %v, want the header and the v0.5.2 token in the inferred tier", records)
	}
}
