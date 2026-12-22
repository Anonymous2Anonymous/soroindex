package phase0

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func makeSummary(network, method, parser, generated string, ledger uint32, declH, declHOf, declC, declCOf int, rulesets []string) Summary {
	var s Summary
	s.Network = network
	s.Method = method
	s.ParserVersion = parser
	s.GeneratedAt = generated
	s.LatestLedger = ledger
	s.RulesetVersions = rulesets
	s.DeclaresAny.ByHash = rate(declH, declHOf)
	s.DeclaresAny.ByContract = rate(declC, declCOf)
	return s
}

func TestTrend_AddPoint_Deterministic(t *testing.T) {
	s1 := makeSummary("testnet", "retention-window", "1", "2026-09-01T00:00:00Z", 5000000, 2, 100, 5, 200, []string{"sep41-v0.5.0"})
	s2 := makeSummary("testnet", "retention-window", "1", "2026-10-01T00:00:00Z", 5097816, 3, 107, 7, 183, []string{"sep41-v0.5.2"})

	var tr Trend
	if err := tr.AddPoint(s1); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if err := tr.AddPoint(s2); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if tr.Network != "testnet" {
		t.Errorf("got network %q, want testnet", tr.Network)
	}
	if len(tr.Points) != 2 {
		t.Fatalf("got %d points, want 2", len(tr.Points))
	}
	if tr.Points[0].LatestLedger != 5000000 {
		t.Errorf("point[0] ledger %d, want 5000000", tr.Points[0].LatestLedger)
	}
	if tr.Points[1].LatestLedger != 5097816 {
		t.Errorf("point[1] ledger %d, want 5097816", tr.Points[1].LatestLedger)
	}

	// Calling AddPoint twice with the same inputs must yield an identical Trend.
	var tr2 Trend
	_ = tr2.AddPoint(s1)
	_ = tr2.AddPoint(s2)
	if len(tr2.Points) != len(tr.Points) {
		t.Errorf("non-deterministic point count: %d vs %d", len(tr2.Points), len(tr.Points))
	}
	for i, pt := range tr.Points {
		pt2 := tr2.Points[i]
		if pt.LatestLedger != pt2.LatestLedger || pt.DeclaresAnyHash.N != pt2.DeclaresAnyHash.N {
			t.Errorf("point[%d] differs between two equal constructions", i)
		}
	}
}

func TestTrend_NetworkMismatch(t *testing.T) {
	s1 := makeSummary("testnet", "retention-window", "1", "2026-09-01T00:00:00Z", 5000000, 0, 100, 0, 200, nil)
	s2 := makeSummary("mainnet", "retention-window", "1", "2026-09-01T00:00:00Z", 1000000, 0, 100, 0, 200, nil)
	var tr Trend
	if err := tr.AddPoint(s1); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if err := tr.AddPoint(s2); err == nil {
		t.Fatal("expected error for network mismatch, got nil")
	}
	if len(tr.Points) != 1 {
		t.Errorf("bad snapshot should not be appended; got %d points", len(tr.Points))
	}
}

func TestTrend_MethodMismatch(t *testing.T) {
	s1 := makeSummary("testnet", "retention-window", "1", "2026-09-01T00:00:00Z", 5000000, 0, 100, 0, 200, nil)
	s2 := makeSummary("testnet", "full-census", "1", "2026-10-01T00:00:00Z", 5097816, 0, 100, 0, 200, nil)
	var tr Trend
	if err := tr.AddPoint(s1); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if err := tr.AddPoint(s2); err == nil {
		t.Fatal("expected error for method mismatch, got nil")
	}
	if len(tr.Points) != 1 {
		t.Errorf("incompatible snapshot should not be appended; got %d points", len(tr.Points))
	}
}

func TestRenderTrend_Empty(t *testing.T) {
	if got := RenderTrend(Trend{}); got != "" {
		t.Errorf("empty trend should render empty string, got %q", got)
	}
}

func TestRenderTrend_Deterministic(t *testing.T) {
	s1 := makeSummary("testnet", "retention-window", "1", "2026-09-01T00:00:00Z", 5000000, 2, 100, 5, 200, []string{"sep41-v0.5.0"})
	s2 := makeSummary("testnet", "retention-window", "1", "2026-10-01T00:00:00Z", 5097816, 3, 107, 7, 183, []string{"sep41-v0.5.2"})

	build := func() string {
		var tr Trend
		_ = tr.AddPoint(s1)
		_ = tr.AddPoint(s2)
		return RenderTrend(tr)
	}

	first := build()
	second := build()
	if first != second {
		t.Error("RenderTrend is not deterministic")
	}

	// Spot-check the rendered content.
	if !strings.Contains(first, "## Trend (Testnet)") {
		t.Error("missing network heading")
	}
	if !strings.Contains(first, "5097816") {
		t.Error("missing latest ledger in output")
	}
	if !strings.Contains(first, "sep41-v0.5.2") {
		t.Error("missing ruleset version in output")
	}
	if !strings.Contains(first, "2026-09-01T00:00:00Z") {
		t.Error("missing first run timestamp")
	}
}

func TestRenderTrend_MethodLabelVisible(t *testing.T) {
	s := makeSummary("testnet", "retention-window", "1", "2026-10-01T00:00:00Z", 5097816, 0, 107, 0, 183, []string{"sep41-v0.5.2"})
	var tr Trend
	_ = tr.AddPoint(s)
	out := RenderTrend(tr)
	if !strings.Contains(out, "retention-window") {
		t.Error("method column should appear in trend output")
	}
}

func withPerSEP(s Summary, declared, inferred []SEPCount) Summary {
	s.PerSEP = declared
	s.InferredPerSEP = inferred
	return s
}

func TestPointFromSummary_PerSEP(t *testing.T) {
	s := withPerSEP(makeSummary("mainnet", "census", "1", "2026-10-07T00:00:00Z", 100, 3, 50, 9, 400, []string{"sep41-v0.5.2"}),
		[]SEPCount{{SEP: 41, Pair: Pair{Hashes: 2, Contracts: 8}}, {SEP: 40, Pair: Pair{Hashes: 1, Contracts: 1}}},
		[]SEPCount{{SEP: 41, Pair: Pair{Hashes: 5, Contracts: 70}}, {SEP: 50, Pair: Pair{}}})
	pt := PointFromSummary(s)
	if len(pt.PerSEP) != 3 {
		t.Fatalf("got %d SEPs, want 3: %+v", len(pt.PerSEP), pt.PerSEP)
	}
	byS := map[int]TrendSEP{}
	for i, c := range pt.PerSEP {
		if i > 0 && pt.PerSEP[i-1].SEP >= c.SEP {
			t.Fatal("per-SEP points not sorted by SEP")
		}
		byS[c.SEP] = c
	}
	if c := byS[41]; c.Declared != (Pair{2, 8}) || c.Inferred == nil || *c.Inferred != (Pair{5, 70}) {
		t.Errorf("SEP 41 = %+v", c)
	}
	if c := byS[40]; c.Declared != (Pair{1, 1}) || c.Inferred != nil {
		t.Errorf("SEP 40 without a rule must be not measured, got %+v", c)
	}
	if c := byS[50]; c.Declared != (Pair{}) || c.Inferred == nil || *c.Inferred != (Pair{}) {
		t.Errorf("SEP 50 with a rule and no match must be a measured zero, got %+v", c)
	}
}

func TestPointFromSummary_OldSummaryUsesSEP41Status(t *testing.T) {
	s := makeSummary("mainnet", "census", "1", "2026-10-07T00:00:00Z", 100, 0, 50, 0, 400, nil)
	s.SEP41.Status = map[string]Pair{"match": {Hashes: 4, Contracts: 12}, "partial": {Hashes: 1}}
	pt := PointFromSummary(s)
	if len(pt.PerSEP) != 1 || pt.PerSEP[0].SEP != 41 || pt.PerSEP[0].Inferred == nil || *pt.PerSEP[0].Inferred != (Pair{4, 12}) {
		t.Fatalf("got %+v", pt.PerSEP)
	}
}

func TestAppendTrend(t *testing.T) {
	dir := t.TempDir()
	prev := withPerSEP(makeSummary("testnet", "retention-window", "1", "2026-09-01T00:00:00Z", 5000000, 2, 100, 5, 200, nil),
		[]SEPCount{{SEP: 41, Pair: Pair{2, 5}}}, []SEPCount{{SEP: 41, Pair: Pair{3, 9}}})
	if err := WriteSummary(dir, prev); err != nil {
		t.Fatal(err)
	}
	next := withPerSEP(makeSummary("testnet", "retention-window", "1", "2026-10-01T00:00:00Z", 5097816, 3, 107, 7, 183, nil),
		[]SEPCount{{SEP: 41, Pair: Pair{3, 7}}}, []SEPCount{{SEP: 41, Pair: Pair{4, 11}}})

	// The first append keeps the summary already on disk as point one.
	if err := AppendTrend(dir, next); err != nil {
		t.Fatal(err)
	}
	pts, err := ReadTrendPoints(dir, "testnet")
	if err != nil || len(pts) != 2 {
		t.Fatalf("got %d points, %v; want 2", len(pts), err)
	}
	if pts[0].GeneratedAt != prev.GeneratedAt || pts[1].GeneratedAt != next.GeneratedAt {
		t.Fatalf("points out of order: %s, %s", pts[0].GeneratedAt, pts[1].GeneratedAt)
	}
	// Appending the same run again replaces it rather than adding a row.
	if err := AppendTrend(dir, next); err != nil {
		t.Fatal(err)
	}
	if pts, _ = ReadTrendPoints(dir, "testnet"); len(pts) != 2 {
		t.Fatalf("re-append duplicated a point: %d points", len(pts))
	}
	if pts[1].PerSEP[0].Inferred == nil || *pts[1].PerSEP[0].Inferred != (Pair{4, 11}) {
		t.Fatalf("point 2 SEP 41 inferred = %+v", pts[1].PerSEP[0].Inferred)
	}
}

func TestReadTrendPoints_MissingAndWrongNetwork(t *testing.T) {
	dir := t.TempDir()
	if pts, err := ReadTrendPoints(dir, "mainnet"); err != nil || pts != nil {
		t.Fatalf("missing file: %v, %v", pts, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "mainnet-trend.json"), []byte(`{"network":"testnet","points":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadTrendPoints(dir, "mainnet"); err == nil {
		t.Fatal("trend file for another network accepted")
	}
}

func TestTrendSeries_SplitsMethods(t *testing.T) {
	a := PointFromSummary(makeSummary("testnet", "retention-window", "1", "2026-09-01T00:00:00Z", 1, 0, 1, 0, 1, nil))
	b := PointFromSummary(makeSummary("testnet", "full-census", "1", "2026-10-01T00:00:00Z", 2, 0, 1, 0, 1, nil))
	c := PointFromSummary(makeSummary("testnet", "retention-window", "1", "2026-11-01T00:00:00Z", 3, 0, 1, 0, 1, nil))
	series := TrendSeries("testnet", []TrendPoint{a, b, c})
	if len(series) != 2 || len(series[0].Points) != 2 || len(series[1].Points) != 1 {
		t.Fatalf("got %+v", series)
	}
	for _, tr := range series {
		for _, pt := range tr.Points {
			if pt.Method != tr.Points[0].Method {
				t.Fatal("a series mixes methods")
			}
		}
	}
}

func TestRenderTrend_PerSEPTable(t *testing.T) {
	s1 := withPerSEP(makeSummary("mainnet", "census", "1", "2026-10-07T00:00:00Z", 100, 3, 50, 9, 400, nil),
		[]SEPCount{{SEP: 40, Pair: Pair{1, 1}}}, []SEPCount{{SEP: 41, Pair: Pair{5, 70}}})
	var tr Trend
	if err := tr.AddPoint(s1); err != nil {
		t.Fatal(err)
	}
	out := RenderTrend(tr)
	for _, want := range []string{
		"### Per-SEP trend (Mainnet)",
		"Method of every row: census",
		"| 2026-10-07T00:00:00Z | 100 | 40 | 1 | 1 | not measured | not measured |",
		"| 2026-10-07T00:00:00Z | 100 | 41 | 0 | 0 | 5 | 70 |",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

func TestRegenerateAdoption_RendersTrendPerMethod(t *testing.T) {
	dir := t.TempDir()
	s1 := withPerSEP(makeSummary("testnet", "retention-window", "1", "2026-09-01T00:00:00Z", 1, 0, 1, 0, 1, nil), []SEPCount{{SEP: 41, Pair: Pair{1, 1}}}, nil)
	s2 := withPerSEP(makeSummary("testnet", "full-census", "1", "2026-10-01T00:00:00Z", 2, 0, 1, 0, 1, nil), []SEPCount{{SEP: 41, Pair: Pair{2, 2}}}, nil)
	if err := WriteSummary(dir, s1); err != nil {
		t.Fatal(err)
	}
	if err := AppendTrend(dir, s2); err != nil {
		t.Fatal(err)
	}
	if err := WriteSummary(dir, s2); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "ADOPTION.md")) // #nosec G304 -- t.TempDir path
	if err != nil {
		t.Fatal(err)
	}
	md := string(b)
	for _, want := range []string{"Method of every row: retention-window", "Method of every row: full-census"} {
		if strings.Count(md, want) != 1 {
			t.Errorf("want one %q section, got %d", want, strings.Count(md, want))
		}
	}
}
