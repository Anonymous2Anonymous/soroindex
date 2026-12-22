package phase0

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"

	"github.com/Soroban-CII/soroindex/internal/ingest"
	"github.com/Soroban-CII/soroindex/internal/match"
)

// TrendPoint is one census run recorded in a trend series. Its fields are
// JSON-tagged because points are kept in <network>-trend.json, so a report
// directory accumulates history across runs that no single summary holds.
type TrendPoint struct {
	GeneratedAt     string     `json:"generated_at"` // RFC 3339 UTC
	LatestLedger    uint32     `json:"latest_ledger"`
	Method          string     `json:"method"`
	ParserVersion   string     `json:"parser_version"`
	RulesetVersions []string   `json:"ruleset_versions"`
	DeclaresAnyHash Rate       `json:"declares_any_by_hash"`
	DeclaresAnyCt   Rate       `json:"declares_any_by_contract"`
	PerSEP          []TrendSEP `json:"per_sep"`
}

// TrendSEP is one SEP's counts at one trend point. Declared is from SEP-47
// meta; Inferred counts interface matches and is nil when no rule file for
// that SEP was loaded in the run, so "not measured" is never shown as zero.
type TrendSEP struct {
	SEP      int   `json:"sep"`
	Declared Pair  `json:"declared"`
	Inferred *Pair `json:"inferred,omitempty"`
}

// Trend accumulates comparable census snapshots for one network and one
// method. Snapshots with incompatible methods are rejected; parser/ruleset
// version differences are recorded in each point for the reader to interpret.
type Trend struct {
	Network string
	Points  []TrendPoint
}

// AddPoint appends s to the trend. It returns a non-nil error when the
// snapshot is incompatible: a different network, or (after the first point) a
// different sampling method. Version differences within the same method are
// kept in each TrendPoint rather than rejected.
func (tr *Trend) AddPoint(s Summary) error {
	return tr.add(PointFromSummary(s), s.Network)
}

func (tr *Trend) add(pt TrendPoint, network string) error {
	if tr.Network == "" {
		tr.Network = network
	}
	if network != tr.Network {
		return fmt.Errorf("network mismatch: trend is %q, snapshot is %q", tr.Network, network)
	}
	if len(tr.Points) > 0 && pt.Method != tr.Points[0].Method {
		return fmt.Errorf("method mismatch: trend uses %q, snapshot uses %q; comparisons across methods are not meaningful", tr.Points[0].Method, pt.Method)
	}
	tr.Points = append(tr.Points, pt)
	return nil
}

// PointFromSummary records s as a trend point. A summary written before
// InferredPerSEP existed still carries the SEP-41 status table, so its
// SEP-41 inferred count is taken from there; other SEPs are then marked not
// measured rather than zero.
func PointFromSummary(s Summary) TrendPoint {
	pt := TrendPoint{
		GeneratedAt:     s.GeneratedAt,
		LatestLedger:    s.LatestLedger,
		Method:          s.Method,
		ParserVersion:   s.ParserVersion,
		RulesetVersions: append([]string{}, s.RulesetVersions...),
		DeclaresAnyHash: s.DeclaresAny.ByHash,
		DeclaresAnyCt:   s.DeclaresAny.ByContract,
	}
	bySEP := map[int]*TrendSEP{}
	get := func(sep int) *TrendSEP {
		if bySEP[sep] == nil {
			bySEP[sep] = &TrendSEP{SEP: sep}
		}
		return bySEP[sep]
	}
	for _, c := range s.PerSEP {
		get(c.SEP).Declared = c.Pair
	}
	inferred := s.InferredPerSEP
	if inferred == nil {
		if m, ok := s.SEP41.Status[string(match.StatusMatch)]; ok {
			inferred = []SEPCount{{SEP: 41, Pair: m}}
		}
	}
	for _, c := range inferred {
		p := c.Pair
		get(c.SEP).Inferred = &p
	}
	for _, t := range bySEP {
		pt.PerSEP = append(pt.PerSEP, *t)
	}
	sort.Slice(pt.PerSEP, func(i, j int) bool { return pt.PerSEP[i].SEP < pt.PerSEP[j].SEP })
	if pt.PerSEP == nil {
		pt.PerSEP = []TrendSEP{}
	}
	return pt
}

// inferredPerSEP counts interface matches per SEP: by hash over measured
// hashes, by contract over the contracts running them. Every SEP a rule file
// covers is listed, with zero counts when nothing matches, so a zero is a
// measurement and an absent SEP means no rule was loaded.
func inferredPerSEP(measured []ingest.WasmResult, contractsByHash map[string]int) []SEPCount {
	per := map[int]*SEPCount{}
	for _, r := range measured {
		for _, m := range r.Matches {
			c := per[m.SEP]
			if c == nil {
				c = &SEPCount{SEP: m.SEP}
				per[m.SEP] = c
			}
			if m.Status == match.StatusMatch {
				c.Hashes++
				c.Contracts += contractsByHash[r.Hash]
			}
		}
	}
	out := make([]SEPCount, 0, len(per))
	for _, c := range per {
		out = append(out, *c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SEP < out[j].SEP })
	return out
}

// trendFile is the on-disk form of <network>-trend.json.
type trendFile struct {
	Network string       `json:"network"`
	Points  []TrendPoint `json:"points"`
}

func trendPath(dir, network string) string {
	return filepath.Join(dir, network+"-trend.json")
}

// ReadTrendPoints reads dir/<network>-trend.json. A missing file is an empty
// history, not an error.
func ReadTrendPoints(dir, network string) ([]TrendPoint, error) {
	b, err := os.ReadFile(trendPath(dir, network)) // #nosec G304 -- operator-chosen report directory
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return decodeTrend(b, network)
}

// decodeTrend parses a <network>-trend.json body and checks it is for
// network.
func decodeTrend(b []byte, network string) ([]TrendPoint, error) {
	var f trendFile
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("%s trend: %w", network, err)
	}
	if f.Network != network {
		return nil, fmt.Errorf("%s trend: file is for network %q", network, f.Network)
	}
	return f.Points, nil
}

// AppendTrend records s in dir/<network>-trend.json. A point with the same
// run time and ledger is replaced rather than duplicated, so rewriting a
// summary (for example with --record-toolchains) does not add a run.
func AppendTrend(dir string, s Summary) error {
	pts, err := ReadTrendPoints(dir, s.Network)
	if err != nil {
		return err
	}
	if len(pts) == 0 {
		// First trend write in a directory that already holds a summary
		// from an earlier run: keep that run as the series' first point
		// before Write replaces the summary.
		prev, err := ReadSummary(dir, s.Network)
		switch {
		case err == nil:
			pts = append(pts, PointFromSummary(prev))
		case !errors.Is(err, fs.ErrNotExist):
			return err
		}
	}
	pt := PointFromSummary(s)
	replaced := false
	for i, old := range pts {
		if old.GeneratedAt == pt.GeneratedAt && old.LatestLedger == pt.LatestLedger {
			pts[i], replaced = pt, true
		}
	}
	if !replaced {
		pts = append(pts, pt)
	}
	sort.SliceStable(pts, func(i, j int) bool { return pts[i].GeneratedAt < pts[j].GeneratedAt })
	js, err := json.MarshalIndent(trendFile{Network: s.Network, Points: pts}, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(trendPath(dir, s.Network), append(js, '\n'))
}

// TrendSeries splits recorded points into one Trend per method, in the order
// each method first appears, so points with different methods are never put
// in the same table.
func TrendSeries(network string, pts []TrendPoint) []Trend {
	var out []Trend
	idx := map[string]int{}
	for _, pt := range pts {
		i, ok := idx[pt.Method]
		if !ok {
			i = len(out)
			idx[pt.Method] = i
			out = append(out, Trend{Network: network})
		}
		// Same network and method by construction, so add cannot fail.
		if err := out[i].add(pt, network); err != nil {
			continue
		}
	}
	return out
}
