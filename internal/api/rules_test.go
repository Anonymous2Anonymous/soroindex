package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/Soroban-CII/soroindex/internal/match"
	"github.com/Soroban-CII/soroindex/rules"
)

// TestRulesMatchesLoadedRuleFiles checks GET /v1/rules against match.LoadRules
// and match.LoadVersions directly, so a rule file change shows here as well as
// in the golden snapshot: every loaded file is listed once, in SEP order, with
// its own version, source, function counts, history and SHA-256 of its bytes.
func TestRulesMatchesLoadedRuleFiles(t *testing.T) {
	s, err := New(Options{Store: apiStore(t, nil), Network: "testnet", RPC: tip{sequence: 1}})
	if err != nil {
		t.Fatal(err)
	}
	w := serve(t, s, "/v1/rules")
	if w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	var got RulesResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}

	loaded, err := match.LoadRules(rules.FS)
	if err != nil {
		t.Fatal(err)
	}
	versions, err := match.LoadVersions(rules.FS, loaded)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Rules) != len(loaded) {
		t.Fatalf("%d rules listed, %d loaded", len(got.Rules), len(loaded))
	}
	for i, r := range loaded {
		g := got.Rules[i]
		raw, err := rules.FS.ReadFile(fmt.Sprintf("sep-%04d.json", r.SEP))
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(raw)
		want := RulesetInfo{
			SEP: r.SEP, RulesetVersion: r.RulesetVersion, Source: r.Source, SHA256: hex.EncodeToString(sum[:]),
			RequiredFunctions: len(r.Required), OptionalFunctions: len(r.Optional),
			HistoryVersions: slices.DeleteFunc(versions.Known(r.SEP), func(v string) bool { return v == r.RulesetVersion }),
		}
		if want.HistoryVersions == nil {
			want.HistoryVersions = []string{}
		}
		if !slices.Equal(g.HistoryVersions, want.HistoryVersions) || g.SEP != want.SEP || g.RulesetVersion != want.RulesetVersion ||
			g.Source != want.Source || g.SHA256 != want.SHA256 || g.RequiredFunctions != want.RequiredFunctions || g.OptionalFunctions != want.OptionalFunctions {
			t.Errorf("rules[%d] = %+v, want %+v", i, g, want)
		}
		if slices.Contains(g.HistoryVersions, g.RulesetVersion) {
			t.Errorf("sep %d lists its current version in history_versions", g.SEP)
		}
	}
	// SEP-41 ships history; the list must be newest first.
	for _, g := range got.Rules {
		if g.SEP == 41 && len(g.HistoryVersions) < 1 {
			t.Errorf("sep 41 has no history versions; rules/history ships some")
		}
	}
}

func TestRulesRejectsQueryParameters(t *testing.T) {
	s, err := New(Options{Store: apiStore(t, nil), Network: "testnet", RPC: tip{sequence: 1}})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/v1/rules?sep=41", "/v1/rules?limit=1"} {
		if w := serve(t, s, path); w.Code != 400 {
			t.Errorf("%s: status %d, want 400", path, w.Code)
		}
	}
	// network is consumed by dispatch, as on every endpoint.
	if w := serve(t, s, "/v1/rules?network=testnet"); w.Code != 200 {
		t.Errorf("network=testnet: status %d, want 200: %s", w.Code, w.Body.String())
	}
}

func TestLoadedRulesNeedsEveryRuleFile(t *testing.T) {
	loaded, err := match.LoadRules(rules.FS)
	if err != nil {
		t.Fatal(err)
	}
	// A rule the FS does not hold cannot be hashed, so it is an error rather
	// than an entry with an empty sha256.
	missing := append(slices.Clone(loaded), match.RuleFile{SEP: 999999, RulesetVersion: "sep999999-v0.0.1"})
	if _, err := loadedRules(rules.FS, missing, match.Versions{}); err == nil {
		t.Fatal("loadedRules accepted a rule file it could not read")
	}
}
