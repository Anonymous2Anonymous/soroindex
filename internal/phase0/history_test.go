package phase0

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/Soroban-CII/soroindex/report"
)

// The adoption history GET /v1/stats/history serves (#274).

const (
	censusMethod = "Census, not a sample."
	sampleMethod = "Sample, not a census."
)

func trendJSON(t *testing.T, network string, pts ...TrendPoint) []byte {
	t.Helper()
	b, err := json.Marshal(trendFile{Network: network, Points: pts})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestReadHistoryFromTheTrendFile(t *testing.T) {
	inferred := Pair{Hashes: 7, Contracts: 27}
	first := TrendPoint{GeneratedAt: "2026-10-07T06:37:37Z", LatestLedger: 100, Method: sampleMethod, ParserVersion: "1",
		RulesetVersions: []string{"sep41-v0.5.2"}, DeclaresAnyHash: Rate{N: 0, Of: 479}, DeclaresAnyCt: Rate{N: 0, Of: 1775}, PerSEP: []TrendSEP{}}
	second := TrendPoint{GeneratedAt: "2026-11-07T06:00:00Z", LatestLedger: 200, Method: sampleMethod, ParserVersion: "2",
		RulesetVersions: []string{"sep41-v0.5.2", "sep50-v0.2.0"}, DeclaresAnyHash: Rate{N: 1, Of: 500, Pct: 0.2}, DeclaresAnyCt: Rate{N: 3, Of: 1800, Pct: 0.16666666666666666},
		PerSEP: []TrendSEP{{SEP: 41, Declared: Pair{Hashes: 1, Contracts: 3}, Inferred: &inferred}, {SEP: 50, Declared: Pair{Hashes: 1, Contracts: 1}}}}
	census := TrendPoint{GeneratedAt: "2026-10-20T00:00:00Z", LatestLedger: 150, Method: censusMethod, ParserVersion: "1",
		RulesetVersions: []string{"sep41-v0.5.2"}, PerSEP: []TrendSEP{}}
	// Out of run order on purpose, with the census between the samples.
	fsys := fstest.MapFS{"testnet-trend.json": {Data: trendJSON(t, "testnet", second, census, first)}}

	h, err := ReadHistory(fsys, "testnet")
	if err != nil {
		t.Fatal(err)
	}
	if h.Network != "testnet" || h.Source == nil || *h.Source != "report/testnet-trend.json" {
		t.Fatalf("network %q, source %v; want testnet from report/testnet-trend.json", h.Network, h.Source)
	}
	if len(h.Series) != 2 || h.Series[0].Method != sampleMethod || h.Series[1].Method != censusMethod {
		t.Fatalf("series = %+v, want the sample series then the census series", h.Series)
	}
	samples := h.Series[0].Points
	if len(samples) != 2 || samples[0].GeneratedAt != first.GeneratedAt || samples[1].GeneratedAt != second.GeneratedAt {
		t.Fatalf("sample points = %+v, want both runs, oldest first", samples)
	}
	for _, pt := range samples {
		if pt.Method != sampleMethod {
			t.Errorf("point %s carries method %q, want its series' method", pt.GeneratedAt, pt.Method)
		}
	}
	if got := samples[1]; got.ParserVersion != "2" || !reflect.DeepEqual(got.RulesetVersions, second.RulesetVersions) || got.DeclaresAnyByContract != second.DeclaresAnyCt {
		t.Errorf("second point = %+v, want the versions and rates it was recorded with", got)
	}
	want := []HistorySEP{{SEP: 41, Declared: Pair{Hashes: 1, Contracts: 3}, Inferred: &inferred}, {SEP: 50, Declared: Pair{Hashes: 1, Contracts: 1}}}
	if !reflect.DeepEqual(samples[1].PerSEP, want) {
		t.Errorf("per_sep = %+v, want %+v", samples[1].PerSEP, want)
	}

	// The served form names inferred explicitly: null is "not measured",
	// where the trend file omits the key.
	b, err := json.Marshal(h)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `{"sep":50,"declared":{"hashes":1,"contracts":1},"inferred":null}`) {
		t.Errorf("SEP-50 is not served with inferred null:\n%s", b)
	}
	if !strings.Contains(string(b), `"per_sep":[]`) {
		t.Errorf("a run with no SEP counts is not served as an empty list:\n%s", b)
	}
}

func TestReadHistoryFallsBackToTheSummary(t *testing.T) {
	s := Summary{Network: "mainnet", GeneratedAt: "2026-10-07T12:09:34Z", LatestLedger: 64817831, ParserVersion: "1",
		RulesetVersions: []string{"sep41-v0.5.2"}, Method: censusMethod,
		PerSEP: []SEPCount{{SEP: 41, Pair: Pair{Hashes: 11, Contracts: 14}}}}
	s.DeclaresAny.ByHash = Rate{N: 13, Of: 2178, Pct: 0.5968778696051423}
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	h, err := ReadHistory(fstest.MapFS{"mainnet-summary.json": {Data: b}}, "mainnet")
	if err != nil {
		t.Fatal(err)
	}
	if h.Source == nil || *h.Source != "report/mainnet-summary.json" {
		t.Fatalf("source = %v, want report/mainnet-summary.json", h.Source)
	}
	if len(h.Series) != 1 || len(h.Series[0].Points) != 1 {
		t.Fatalf("series = %+v, want one run", h.Series)
	}
	pt := h.Series[0].Points[0]
	if pt.GeneratedAt != s.GeneratedAt || pt.LatestLedger != s.LatestLedger || pt.Method != censusMethod || pt.DeclaresAnyByHash != s.DeclaresAny.ByHash {
		t.Errorf("point = %+v, want the summary's run", pt)
	}
	if len(pt.PerSEP) != 1 || pt.PerSEP[0].Declared != (Pair{Hashes: 11, Contracts: 14}) || pt.PerSEP[0].Inferred != nil {
		t.Errorf("per_sep = %+v, want SEP-41 declared 11/14, inferred not measured", pt.PerSEP)
	}
}

func TestReadHistoryWithoutDataIsEmpty(t *testing.T) {
	h, err := ReadHistory(fstest.MapFS{"testnet-summary.json": {Data: []byte(`{}`)}}, "mainnet")
	if err != nil {
		t.Fatal(err)
	}
	if h.Network != "mainnet" || h.Source != nil || h.Series == nil || len(h.Series) != 0 {
		t.Fatalf("history = %+v, want mainnet with no source and an empty series list", h)
	}
	b, err := json.Marshal(h)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `{"network":"mainnet","source":null,"series":[]}` {
		t.Errorf("served as %s", b)
	}
}

func TestReadHistoryRejects(t *testing.T) {
	for _, tt := range []struct {
		name, network string
		fsys          fstest.MapFS
		want          string
	}{
		{"a trend file for another network", "testnet", fstest.MapFS{"testnet-trend.json": {Data: []byte(`{"network":"mainnet","points":[]}`)}}, `file is for network "mainnet"`},
		{"a summary for another network", "testnet", fstest.MapFS{"testnet-summary.json": {Data: []byte(`{"network":"mainnet"}`)}}, `file is for network "mainnet"`},
		{"a malformed trend file", "testnet", fstest.MapFS{"testnet-trend.json": {Data: []byte(`{"points":`)}}, "testnet trend"},
		{"a malformed summary", "testnet", fstest.MapFS{"testnet-summary.json": {Data: []byte(`[`)}}, "testnet summary"},
		{"a network name with a path", "../testnet", fstest.MapFS{}, "invalid network name"},
		{"a network name with a separator", "a/b", fstest.MapFS{}, "invalid network name"},
		{"an empty network name", "", fstest.MapFS{}, "invalid network name"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := ReadHistory(tt.fsys, tt.network); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v, want one mentioning %q", err, tt.want)
			}
		})
	}
}

// TestEmbeddedReportHasAHistoryPerNetwork reads the report data committed
// with this build, which is what the API serves. It pins no numbers: the
// monthly report run changes them.
func TestEmbeddedReportHasAHistoryPerNetwork(t *testing.T) {
	for _, network := range []string{"mainnet", "testnet"} {
		t.Run(network, func(t *testing.T) {
			h, err := ReadHistory(report.FS, network)
			if err != nil {
				t.Fatal(err)
			}
			if h.Source == nil || !strings.HasPrefix(*h.Source, "report/"+network+"-") {
				t.Fatalf("source = %v, want a %s report file", h.Source, network)
			}
			if len(h.Series) == 0 {
				t.Fatal("the committed report holds no run")
			}
			for _, series := range h.Series {
				if series.Method == "" || len(series.Points) == 0 {
					t.Errorf("series %+v has no method or no points", series)
				}
				for _, pt := range series.Points {
					if pt.GeneratedAt == "" || pt.LatestLedger == 0 || pt.ParserVersion == "" || pt.Method != series.Method {
						t.Errorf("point %+v is missing its run time, ledger, parser version or method", pt)
					}
				}
			}
		})
	}
}
