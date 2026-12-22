package api

import (
	"context"
	"encoding/csv"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/Soroban-CII/soroindex/internal/store"
)

// csvTag is an executable-reference tag that needs every RFC 4180 escape: a
// comma, a double quote and a line break. Tags are chosen by the reference
// owner, so the API must not assume they are plain.
const csvTag = "tag, with \"quotes\"\nand a newline"

// csvServer serves three live contracts that sort as plain, sac, ref: a
// Wasm contract that declares SEP-41, a SAC, and a reference contract
// whose tag is csvTag and whose Wasm declares SEP-41.
func csvServer(t *testing.T, corsOrigins ...string) (*Server, []string) {
	t.Helper()
	plain, sac, ref, owner := catalogID(t, 1), catalogID(t, 2), catalogID(t, 3), catalogID(t, 9)
	hash := fmt.Sprintf("%064x", 1)
	ro := apiStore(t, func(w *store.Store) {
		ctx := context.Background()
		tx, err := w.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		rows := []store.ContractRow{
			{ID: plain, Kind: "wasm", CurrentWasmHash: hash, UpdatedLedger: 100},
			{ID: sac, Kind: "sac", SACAsset: "native", UpdatedLedger: 100},
			{ID: ref, Kind: "wasm_ref", CurrentWasmHash: hash, ExecRefOwner: owner, ExecRefTag: csvTag, UpdatedLedger: 100},
		}
		for _, c := range rows {
			if err := tx.UpsertContract(ctx, c); err != nil {
				t.Fatal(err)
			}
		}
		if err := tx.UpsertWasm(ctx, store.WasmRow{Hash: hash, HasMeta: true, HasSpec: true, MetaJSON: "[]", ParseStatus: "ok", ParserVersion: "1"}); err != nil {
			t.Fatal(err)
		}
		if err := tx.ReplaceClaims(ctx, hash, "sep47-meta", []store.ClaimRow{{SEP: 41, RawToken: "41"}}); err != nil {
			t.Fatal(err)
		}
		if err := tx.SetLastLedger(ctx, 100); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	})
	s, err := New(Options{Store: ro, Network: "testnet", RPC: tip{sequence: 103}, Rulesets: map[int]string{41: "current"}, CORSAllowedOrigins: corsOrigins})
	if err != nil {
		t.Fatal(err)
	}
	return s, []string{plain, sac, ref, owner, hash}
}

func getAccept(t *testing.T, s *Server, path, accept string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	return w
}

func readCSV(t *testing.T, body string) [][]string {
	t.Helper()
	records, err := csv.NewReader(strings.NewReader(body)).ReadAll()
	if err != nil {
		t.Fatalf("body is not CSV: %v\n%s", err, body)
	}
	return records
}

func TestAcceptQualityFollowsTheMostSpecificRange(t *testing.T) {
	tests := []struct {
		name, accept string
		csv, json    int
	}{
		{"no ranges", "", 0, 0},
		{"exact types", "text/csv, application/json", 1000, 1000},
		{"q-values", "text/csv;q=0.9, application/json;q=0.8", 900, 800},
		{"specific range beats wildcard", "text/csv;q=0.2, */*", 200, 1000},
		{"type wildcard", "text/*", 1000, 0},
		{"full wildcard", "*/*;q=0.5", 500, 500},
		{"case and spaces", " TEXT/CSV ; Q=0.7 , Application/Json;q=0.6", 700, 600},
		{"media parameters are ignored", "text/csv; charset=utf-8; header=present", 1000, 0},
		{"q of zero refuses", "text/csv;q=0, application/json", 0, 1000},
		{"invalid q drops the range", "text/csv;q=2, text/csv;q=abc, text/csv;q=0.1234", 0, 0},
		{"one with zeros", "text/csv;q=1.000", 1000, 0},
		{"one with a fraction is invalid", "text/csv;q=1.5", 0, 0},
		{"a range without a slash is ignored", "csv, json", 0, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			values := []string{tt.accept}
			if got := acceptQuality(values, "text", "csv"); got != tt.csv {
				t.Errorf("text/csv quality = %d, want %d", got, tt.csv)
			}
			if got := acceptQuality(values, "application", "json"); got != tt.json {
				t.Errorf("application/json quality = %d, want %d", got, tt.json)
			}
		})
	}
}

func TestContractsNegotiateCSVOnlyWhenPreferred(t *testing.T) {
	s, _ := csvServer(t)
	tests := []struct {
		accept string
		csv    bool
	}{
		{"", false},
		{"*/*", false},
		{"application/json", false},
		{"text/csv, application/json", false}, // a tie keeps the JSON default
		{"application/json;q=0.5, text/csv", true},
		{"text/csv", true},
		{"text/*", true},
		{"text/csv;q=0", false},
		{"text/html", false},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("Accept %q", tt.accept), func(t *testing.T) {
			w := getAccept(t, s, "/v1/contracts", tt.accept)
			if w.Code != http.StatusOK {
				t.Fatalf("status %d: %s", w.Code, w.Body)
			}
			if !hasVary(w.Header(), "Accept") {
				t.Errorf("Vary = %q, want Accept", w.Header().Values("Vary"))
			}
			ct := w.Header().Get("Content-Type")
			if tt.csv {
				if ct != csvContentType {
					t.Fatalf("Content-Type %q, want %q", ct, csvContentType)
				}
				if got := readCSV(t, w.Body.String())[0]; strings.Join(got, ",") != strings.Join(store.ContractCSVHeader(), ",") {
					t.Fatalf("header row %q, want %q", got, store.ContractCSVHeader())
				}
				return
			}
			if ct != "application/json" {
				t.Fatalf("Content-Type %q, want application/json", ct)
			}
		})
	}
}

func TestContractsCSVMatchesTheJSONPage(t *testing.T) {
	s, ids := csvServer(t)
	plain, sac, ref, owner, hash := ids[0], ids[1], ids[2], ids[3], ids[4]
	tests := []struct {
		name, query string
		want        [][]string
	}{
		{"declared tier, reference tag escaped", "implements=41", [][]string{
			{plain, "wasm", hash, "", "", "false", "declared"},
			{ref, "wasm_ref", hash, owner, csvTag, "false", "declared"},
		}},
		{"protocol tier has no hash", "tier=protocol", [][]string{
			{sac, "sac", "", "", "", "false", "protocol"},
		}},
		{"nothing matches: header only", "implements=40", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := getAccept(t, s, "/v1/contracts?"+tt.query, "text/csv")
			if w.Code != http.StatusOK {
				t.Fatalf("status %d: %s", w.Code, w.Body)
			}
			got := readCSV(t, w.Body.String())
			want := append([][]string{store.ContractCSVHeader()}, tt.want...)
			if fmt.Sprint(got) != fmt.Sprint(want) {
				t.Fatalf("rows\n%q\nwant\n%q", got, want)
			}
			if link := w.Header().Get("Link"); link != "" {
				t.Errorf("one page only, but Link = %q", link)
			}
		})
	}
}

func TestContractsCSVEscapesPerRFC4180(t *testing.T) {
	s, ids := csvServer(t)
	w := getAccept(t, s, "/v1/contracts?kind=wasm_ref", "text/csv")
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	// Every row ends in CRLF; the field with a comma, quote and line break
	// is quoted, its quotes doubled and its line break kept inside quotes.
	want := strings.Join(store.ContractCSVHeader(), ",") + "\r\n" +
		ids[2] + ",wasm_ref," + ids[4] + "," + ids[3] + `,"tag, with ""quotes""` + "\r\n" + `and a newline",false,declared` + "\r\n"
	if w.Body.String() != want {
		t.Fatalf("body\n%q\nwant\n%q", w.Body.String(), want)
	}
}

func TestContractsCSVPagesThroughLinkHeader(t *testing.T) {
	s, ids := csvServer(t)
	path := "/v1/contracts?implements=41&limit=1"
	var seen []string
	for page := 0; ; page++ {
		if page > 3 {
			t.Fatal("pagination did not end")
		}
		w := getAccept(t, s, path, "text/csv")
		if w.Code != http.StatusOK {
			t.Fatalf("page %d status %d: %s", page, w.Code, w.Body)
		}
		rows := readCSV(t, w.Body.String())
		if len(rows) != 2 {
			t.Fatalf("page %d: %d rows, want a header and one contract", page, len(rows))
		}
		seen = append(seen, rows[1][0])
		link := w.Header().Get("Link")
		if link == "" {
			break
		}
		target, ok := strings.CutPrefix(link, "<")
		target, rel, ok2 := strings.Cut(target, ">")
		if !ok || !ok2 || rel != `; rel="next"` {
			t.Fatalf("page %d: Link %q is not one rel=next target", page, link)
		}
		u, err := url.Parse(target)
		if err != nil || u.Path != "/v1/contracts" || u.IsAbs() {
			t.Fatalf("page %d: Link target %q is not a relative /v1/contracts reference", page, target)
		}
		q := u.Query()
		if q.Get("implements") != "41" || q.Get("limit") != "1" || q.Get("network") != "testnet" || q.Get("cursor") == "" {
			t.Fatalf("page %d: Link target %q does not keep the filters, network and cursor", page, target)
		}
		path = target
	}
	if want := []string{ids[0], ids[2]}; fmt.Sprint(seen) != fmt.Sprint(want) {
		t.Fatalf("pages returned %q, want %q", seen, want)
	}
}

func TestContractsJSONHasNoLinkHeader(t *testing.T) {
	s, _ := csvServer(t)
	w := getAccept(t, s, "/v1/contracts?implements=41&limit=1", "")
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("status %d, Content-Type %q", w.Code, w.Header().Get("Content-Type"))
	}
	if link := w.Header().Get("Link"); link != "" {
		t.Fatalf("JSON carries next_cursor in the body, but Link = %q", link)
	}
}

func TestCSVErrorsAndLookupsStayJSON(t *testing.T) {
	s, ids := csvServer(t)
	for _, path := range []string{
		"/v1/contracts?tier=bogus",
		"/v1/contracts?limit=0",
		"/v1/contracts?ids=" + ids[0],
		"/v1/wasm/NOT-A-HASH",
		"/v1/wasm/" + strings.Repeat("0", 64),
	} {
		t.Run(path, func(t *testing.T) {
			w := getAccept(t, s, path, "text/csv")
			if ct := w.Header().Get("Content-Type"); ct != "application/json" {
				t.Fatalf("status %d, Content-Type %q, want application/json: %s", w.Code, ct, w.Body)
			}
		})
	}
}

func TestWasmListsItsContractsAsCSV(t *testing.T) {
	s, ids := csvServer(t)
	plain, ref, owner, hash := ids[0], ids[2], ids[3], ids[4]
	w := getAccept(t, s, "/v1/wasm/"+hash+"?limit=1", "text/csv")
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != csvContentType {
		t.Fatalf("status %d, Content-Type %q: %s", w.Code, w.Header().Get("Content-Type"), w.Body)
	}
	if !hasVary(w.Header(), "Accept") {
		t.Errorf("Vary = %q, want Accept", w.Header().Values("Vary"))
	}
	rows := readCSV(t, w.Body.String())
	want := [][]string{store.ContractCSVHeader(), {plain, "wasm", hash, "", "", "false", ""}}
	if fmt.Sprint(rows) != fmt.Sprint(want) {
		t.Fatalf("first page\n%q\nwant\n%q", rows, want)
	}
	link := w.Header().Get("Link")
	target, _, _ := strings.Cut(strings.TrimPrefix(link, "<"), ">")
	u, err := url.Parse(target)
	if err != nil || u.Path != "/v1/wasm/"+hash || u.Query().Get("cursor") == "" {
		t.Fatalf("Link %q does not continue the Wasm listing", link)
	}
	next := getAccept(t, s, target, "text/csv")
	rows = readCSV(t, next.Body.String())
	want = [][]string{store.ContractCSVHeader(), {ref, "wasm_ref", hash, owner, csvTag, "false", ""}}
	if fmt.Sprint(rows) != fmt.Sprint(want) || next.Header().Get("Link") != "" {
		t.Fatalf("second page\n%q (Link %q)\nwant\n%q and no Link", rows, next.Header().Get("Link"), want)
	}
}

func TestCSVAndJSONHaveDifferentETags(t *testing.T) {
	s, _ := csvServer(t)
	jsonResp := getAccept(t, s, "/v1/contracts?implements=41", "")
	csvResp := getAccept(t, s, "/v1/contracts?implements=41", "text/csv")
	jsonTag, csvTag := jsonResp.Header().Get("ETag"), csvResp.Header().Get("ETag")
	if jsonTag == "" || csvTag == "" || jsonTag == csvTag {
		t.Fatalf("JSON ETag %q and CSV ETag %q must both be set and differ", jsonTag, csvTag)
	}
	// The JSON tag does not validate a cached CSV body, nor the reverse.
	for _, tc := range []struct{ accept, inm string }{{"text/csv", jsonTag}, {"", csvTag}} {
		req := httptest.NewRequest(http.MethodGet, "/v1/contracts?implements=41", nil)
		if tc.accept != "" {
			req.Header.Set("Accept", tc.accept)
		}
		req.Header.Set("If-None-Match", tc.inm)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Errorf("Accept %q with the other representation's tag: status %d, want 200", tc.accept, w.Code)
		}
	}
	// Each representation's own tag still revalidates it.
	req := httptest.NewRequest(http.MethodGet, "/v1/contracts?implements=41", nil)
	req.Header.Set("Accept", "text/csv")
	req.Header.Set("If-None-Match", csvTag)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusNotModified || !hasVary(w.Header(), "Accept") {
		t.Fatalf("CSV revalidation: status %d, Vary %q; want 304 with Vary: Accept", w.Code, w.Header().Values("Vary"))
	}
}

func TestCSVKeepsCORSVaryOrigin(t *testing.T) {
	s, _ := csvServer(t, "https://app.example")
	req := httptest.NewRequest(http.MethodGet, "/v1/contracts", nil)
	req.Header.Set("Origin", "https://app.example")
	req.Header.Set("Accept", "text/csv")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	if !hasVary(w.Header(), "Origin") || !hasVary(w.Header(), "Accept") {
		t.Fatalf("Vary = %q, want both Origin and Accept", w.Header().Values("Vary"))
	}
}
