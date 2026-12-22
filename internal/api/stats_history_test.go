package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/Soroban-CII/soroindex/internal/phase0"
	"github.com/Soroban-CII/soroindex/internal/store"
)

// GET /v1/stats/history (#274).

func historyServer(t *testing.T, reportFS fstest.MapFS) *Server {
	t.Helper()
	opts := Options{Store: apiStore(t, func(*store.Store) {}), Network: "testnet", RPC: tip{sequence: 103}}
	if reportFS != nil {
		opts.ReportFS = reportFS
	}
	s, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func readHistory(t *testing.T, w *httptest.ResponseRecorder) phase0.History {
	t.Helper()
	if w.Code != 200 {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}
	var h phase0.History
	if err := json.Unmarshal(w.Body.Bytes(), &h); err != nil {
		t.Fatal(err)
	}
	return h
}

func TestStatsHistoryServesTheRecordedSeries(t *testing.T) {
	trend, err := os.ReadFile("testdata/report/testnet-trend.json")
	if err != nil {
		t.Fatal(err)
	}
	s := historyServer(t, fstest.MapFS{"testnet-trend.json": {Data: trend}})
	h := readHistory(t, serve(t, s, "/v1/stats/history"))
	if h.Network != "testnet" || h.Source == nil || *h.Source != "report/testnet-trend.json" {
		t.Fatalf("network %q from %v, want testnet from report/testnet-trend.json", h.Network, h.Source)
	}
	if len(h.Series) != 2 || len(h.Series[0].Points) != 2 || len(h.Series[1].Points) != 1 {
		t.Fatalf("series = %+v, want two runs with the first method and one with the second", h.Series)
	}
	if last := h.Series[1].Points[0]; last.ParserVersion != "2" || last.Method != h.Series[1].Method {
		t.Errorf("last run = %+v, want parser version 2 under its series' method", last)
	}
	if w := serve(t, s, "/v1/stats/history?network=testnet"); w.Code != 200 {
		t.Errorf("a single-network server refused its own network: %d", w.Code)
	}
}

func TestStatsHistoryWithoutReportDataIsEmpty(t *testing.T) {
	s := historyServer(t, fstest.MapFS{"mainnet-summary.json": {Data: []byte(`{"network":"mainnet"}`)}})
	w := serve(t, s, "/v1/stats/history")
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"network":"testnet","source":null,"series":[]}` {
		t.Fatalf("status %d, body %s; want 200 with no source and no series", w.Code, w.Body.String())
	}
}

func TestStatsHistoryErrors(t *testing.T) {
	s := historyServer(t, fstest.MapFS{"testnet-trend.json": {Data: []byte(`{"network":"testnet","points":`)}})
	code, errCode, message := errorBody(t, s, "/v1/stats/history")
	if code != 500 || errCode != "internal" || message != "cannot read the adoption history" {
		t.Errorf("malformed report = %d %s %q, want 500 internal", code, errCode, message)
	}
	for _, query := range []string{"limit=1", "network=mainnet"} {
		if code, _, _ := errorBody(t, s, "/v1/stats/history?"+query); code != 400 {
			t.Errorf("?%s = %d, want 400", query, code)
		}
	}
}

// TestStatsHistoryIsNotTagged pins the ETag exclusion: the body comes from
// report data built into the binary, which the tag's index position does
// not track, so a conditional request always gets the body.
func TestStatsHistoryIsNotTagged(t *testing.T) {
	s := historyServer(t, nil)
	w := getWith(t, s, "/v1/stats/history", "*")
	if w.Code != 200 || w.Header().Get("ETag") != "" {
		t.Fatalf("status %d, ETag %q; want 200 and no tag", w.Code, w.Header().Get("ETag"))
	}
}

// TestStatsHistoryDefaultsToTheEmbeddedReport serves the report committed
// with this build, as a server with no ReportFS does, for each network.
func TestStatsHistoryDefaultsToTheEmbeddedReport(t *testing.T) {
	testnet, mainnet := apiStore(t, func(*store.Store) {}), apiStore(t, func(*store.Store) {})
	s, err := New(Options{Networks: map[string]Backend{
		"testnet": {Store: testnet, Network: "testnet", RPC: tip{sequence: 103}},
		"mainnet": {Store: mainnet, Network: "mainnet", RPC: tip{sequence: 205}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	for _, network := range []string{"testnet", "mainnet"} {
		req := httptest.NewRequest(http.MethodGet, "/v1/stats/history?network="+network, nil).WithContext(context.Background())
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		h := readHistory(t, w)
		if h.Network != network || h.Source == nil || !strings.HasPrefix(*h.Source, "report/"+network+"-") || len(h.Series) == 0 {
			t.Errorf("%s history = %+v, want the committed %s report", network, h, network)
		}
		checkAgainstSchema(t, publishedSchemas(t), "stats-history", w.Body.Bytes())
	}
}
