package api

import (
	"net/http"

	"github.com/Soroban-CII/soroindex/internal/phase0"
)

func (s *Server) stats(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		writeError(w, 400, "bad_request", "stats takes no query parameters")
		return
	}
	b := backendFrom(r.Context())
	d, err := b.Store.Stats(r.Context(), b.Network, s.options.Rulesets)
	if detailError(w, err) {
		return
	}
	writeJSON(w, 200, d)
}

// toolchains reports the Rust, soroban-sdk and Stellar CLI versions found in
// stored Wasm meta, with declaration and SEP-41 match rates per version.
func (s *Server) toolchains(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		writeError(w, 400, "bad_request", "toolchain statistics take no query parameters")
		return
	}
	b := backendFrom(r.Context())
	d, err := b.Store.Toolchains(r.Context(), b.Network, s.options.Rulesets)
	if detailError(w, err) {
		return
	}
	writeJSON(w, 200, d)
}

// statsHistory serves the adoption trend that phase0 recorded for the
// served network: one series per census method, each point with the
// method, parser and ruleset versions it was measured with. It reads the
// report data the server was built with (Options.ReportFS), never the
// index, so it answers the same whatever the index has synced.
func (s *Server) statsHistory(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		writeError(w, 400, "bad_request", "stats history takes no query parameters")
		return
	}
	b := backendFrom(r.Context())
	h, err := phase0.ReadHistory(s.options.ReportFS, b.Network)
	if err != nil {
		writeError(w, 500, "internal", "cannot read the adoption history")
		return
	}
	writeJSON(w, 200, h)
}
