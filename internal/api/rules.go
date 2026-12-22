package api

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"net/http"

	"github.com/Soroban-CII/soroindex/internal/match"
)

// RulesetInfo describes one rule file the server loaded. Clients reading an
// inferred result need to know exactly which rules produced it: the
// ruleset_version names them, and SHA256 pins the bytes, so two servers
// reporting the same version with different files can be told apart.
type RulesetInfo struct {
	SEP            int    `json:"sep"`
	RulesetVersion string `json:"ruleset_version"`
	Source         string `json:"source"`
	// SHA256 is the lowercase hex SHA-256 of the rule file as loaded, the
	// value sync stores in interface_matches.rule_file_sha256.
	SHA256            string `json:"sha256"`
	RequiredFunctions int    `json:"required_functions"`
	OptionalFunctions int    `json:"optional_functions"`
	// HistoryVersions are the older versions of this SEP shipped in
	// rules/history, newest first, that matched_version can report. The
	// current ruleset_version is not repeated here.
	HistoryVersions []string `json:"history_versions"`
}

// RulesResponse is the GET /v1/rules body, one entry per loaded rule file
// in SEP order.
type RulesResponse struct {
	Rules []RulesetInfo `json:"rules"`
}

// loadedRules builds the /v1/rules body once, from the rule files the server
// matched against and the history it loaded with them. The SHA-256 is taken
// over the same file LoadRules parsed, so it cannot describe other bytes.
func loadedRules(fsys fs.FS, current []match.RuleFile, versions match.Versions) (RulesResponse, error) {
	out := RulesResponse{Rules: make([]RulesetInfo, 0, len(current))}
	for _, r := range current {
		raw, err := fs.ReadFile(fsys, fmt.Sprintf("sep-%04d.json", r.SEP))
		if err != nil {
			return RulesResponse{}, fmt.Errorf("api: hash rule file for sep %d: %w", r.SEP, err)
		}
		sum := sha256.Sum256(raw)
		history := []string{}
		for _, v := range versions.Known(r.SEP) {
			if v != r.RulesetVersion {
				history = append(history, v)
			}
		}
		out.Rules = append(out.Rules, RulesetInfo{
			SEP:               r.SEP,
			RulesetVersion:    r.RulesetVersion,
			Source:            r.Source,
			SHA256:            hex.EncodeToString(sum[:]),
			RequiredFunctions: len(r.Required),
			OptionalFunctions: len(r.Optional),
			HistoryVersions:   history,
		})
	}
	return out, nil
}

func (s *Server) rulesets(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		writeError(w, 400, "bad_request", "rules takes no query parameters")
		return
	}
	writeJSON(w, 200, s.rules)
}
