// Package report embeds the committed Phase 0 report data, so the sep47idx
// binary carries the adoption history recorded up to its build. The API
// serves it as GET /v1/stats/history (phase0.ReadHistory).
package report

import "embed"

// FS holds report/*.json: each network's <network>-summary.json and, once
// a phase0 run has written it, its <network>-trend.json. The CSV exports
// are not embedded.
//
//go:embed *.json
var FS embed.FS
