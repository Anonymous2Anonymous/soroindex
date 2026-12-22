package phase0

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strings"
)

// History is one network's adoption trend as GET /v1/stats/history serves
// it: the recorded census runs, split into one series per method so runs
// measured differently are never compared in one table (TrendSeries).
type History struct {
	Network string `json:"network"`
	// Source is the report file the points were read from, for example
	// report/testnet-trend.json; null when the report holds no run for
	// the network.
	Source *string         `json:"source"`
	Series []HistorySeries `json:"series"`
}

// HistorySeries is the runs that used one method, oldest first.
type HistorySeries struct {
	Method string         `json:"method"`
	Points []HistoryPoint `json:"points"`
}

// HistoryPoint is one run. It carries the method, parser version and
// ruleset versions it was measured with, because a rate means something
// only next to how it was measured.
type HistoryPoint struct {
	GeneratedAt           string       `json:"generated_at"`
	LatestLedger          uint32       `json:"latest_ledger"`
	Method                string       `json:"method"`
	ParserVersion         string       `json:"parser_version"`
	RulesetVersions       []string     `json:"ruleset_versions"`
	DeclaresAnyByHash     Rate         `json:"declares_any_by_hash"`
	DeclaresAnyByContract Rate         `json:"declares_any_by_contract"`
	PerSEP                []HistorySEP `json:"per_sep"`
}

// HistorySEP is one SEP's counts at one run. Inferred is null when the run
// loaded no rule file for the SEP, so "not measured" never reads as zero.
type HistorySEP struct {
	SEP      int   `json:"sep"`
	Declared Pair  `json:"declared"`
	Inferred *Pair `json:"inferred"`
}

// reportPrefix is how History.Source names a file of fsys: fsys is the
// repository's report/ directory (report.FS) in a build.
const reportPrefix = "report/"

// ReadHistory reads network's adoption trend from fsys, a report directory.
// The points come from <network>-trend.json, which every phase0 run appends
// to (AppendTrend). A report whose runs all predate the trend file holds
// only <network>-summary.json, the last run, which is then the single point,
// as RegenerateAdoption reads it. With neither file the history is empty,
// Source is nil, and there is no error.
func ReadHistory(fsys fs.FS, network string) (History, error) {
	h := History{Network: network, Series: []HistorySeries{}}
	if network == "" || strings.ContainsAny(network, `/\`) || !fs.ValidPath(network) {
		return h, fmt.Errorf("history: invalid network name %q", network)
	}
	var pts []TrendPoint
	name := network + "-trend.json"
	b, err := fs.ReadFile(fsys, name)
	switch {
	case err == nil:
		if pts, err = decodeTrend(b, network); err != nil {
			return h, err
		}
	case errors.Is(err, fs.ErrNotExist):
		name = network + "-summary.json"
		b, err = fs.ReadFile(fsys, name)
		if errors.Is(err, fs.ErrNotExist) {
			return h, nil
		}
		if err != nil {
			return h, fmt.Errorf("%s summary: %w", network, err)
		}
		var s Summary
		if err := json.Unmarshal(b, &s); err != nil {
			return h, fmt.Errorf("%s summary: %w", network, err)
		}
		if s.Network != network {
			return h, fmt.Errorf("%s summary: file is for network %q", network, s.Network)
		}
		pts = []TrendPoint{PointFromSummary(s)}
	default:
		return h, fmt.Errorf("%s trend: %w", network, err)
	}
	source := reportPrefix + name
	h.Source = &source
	// AppendTrend keeps the file in run order; a hand-edited file may not
	// be, and the series are documented oldest first. RFC 3339 UTC times
	// sort as strings.
	sort.SliceStable(pts, func(i, j int) bool { return pts[i].GeneratedAt < pts[j].GeneratedAt })
	for _, tr := range TrendSeries(network, pts) {
		series := HistorySeries{Method: tr.Points[0].Method, Points: make([]HistoryPoint, 0, len(tr.Points))}
		for _, pt := range tr.Points {
			series.Points = append(series.Points, historyPoint(pt))
		}
		h.Series = append(h.Series, series)
	}
	return h, nil
}

func historyPoint(pt TrendPoint) HistoryPoint {
	out := HistoryPoint{
		GeneratedAt: pt.GeneratedAt, LatestLedger: pt.LatestLedger, Method: pt.Method, ParserVersion: pt.ParserVersion,
		RulesetVersions:   append([]string{}, pt.RulesetVersions...),
		DeclaresAnyByHash: pt.DeclaresAnyHash, DeclaresAnyByContract: pt.DeclaresAnyCt,
		PerSEP: make([]HistorySEP, 0, len(pt.PerSEP)),
	}
	for _, s := range pt.PerSEP {
		out.PerSEP = append(out.PerSEP, HistorySEP(s))
	}
	return out
}
