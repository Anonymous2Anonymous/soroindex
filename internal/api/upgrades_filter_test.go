package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Soroban-CII/soroindex/internal/store"
	"github.com/stellar/go-stellar-sdk/strkey"
)

func filterContractID(t *testing.T, i byte) string {
	t.Helper()
	var raw [32]byte
	raw[31] = i
	id, err := strkey.Encode(strkey.VersionByteContract, raw[:])
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// upgradeFilterServer serves a store in which contract A is created at 10
// declaring SEP-41 (match), upgraded at 20 to code that still declares it,
// and at 30 to code that no longer declares it; contract B is created at 15
// with no claim and upgraded at 25 to code whose SEP-41 status is partial.
func upgradeFilterServer(t *testing.T) (string, string, string) {
	t.Helper()
	a, b := filterContractID(t, 1), filterContractID(t, 2)
	hash := func(c byte) string { return strings.Repeat(string(c), 64) }
	const ruleset = "sep41-v0.5.2"
	ro := apiStore(t, func(w *store.Store) {
		ctx := context.Background()
		tx, err := w.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range []byte("12345") {
			if err := tx.UpsertWasm(ctx, store.WasmRow{Hash: hash(c), FirstSeenLedger: 1, ParseStatus: "ok", ParserVersion: "1"}); err != nil {
				t.Fatal(err)
			}
		}
		for _, h := range []string{hash('1'), hash('2')} {
			if err := tx.ReplaceClaims(ctx, h, "sep47-meta", []store.ClaimRow{{SEP: 41, RawToken: "41"}}); err != nil {
				t.Fatal(err)
			}
		}
		for h, status := range map[string]string{hash('1'): "match", hash('2'): "match", hash('5'): "partial"} {
			if err := tx.UpsertMatch(ctx, store.MatchRow{Hash: h, SEP: 41, RulesetVersion: ruleset, Status: status, MissingJSON: "[]", MismatchedJSON: "[]", MatchedVariantsJSON: "{}", ComputedAt: "2026-12-22T00:00:00Z"}); err != nil {
				t.Fatal(err)
			}
		}
		for _, v := range []struct {
			id   string
			hash string
			at   uint32
		}{{a, hash('1'), 10}, {b, hash('4'), 15}, {a, hash('2'), 20}, {b, hash('5'), 25}, {a, hash('3'), 30}} {
			if err := tx.UpsertContract(ctx, store.ContractRow{ID: v.id, Kind: "wasm", CurrentWasmHash: v.hash, UpdatedLedger: v.at}); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.SetVersion(ctx, store.Version{ContractID: v.id, WasmHash: v.hash, FromLedger: v.at}); err != nil {
				t.Fatal(err)
			}
		}
		if err := tx.SetLastLedger(ctx, 30); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	})
	s, err := New(Options{Store: ro, Network: "testnet", RPC: tip{sequence: 30}, Rulesets: map[int]string{41: ruleset}})
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), TestTickerIntervalKey, 10*time.Millisecond)
		s.ServeHTTP(w, r.WithContext(ctx))
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	return "http://" + listener.Addr().String(), a, b
}

// streamIDs reads the stream for a moment and returns each event's id and
// the contract_id of its data, in order.
func streamIDs(t *testing.T, url, lastEventID string) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if lastEventID != "" {
		req.Header.Set("Last-Event-ID", lastEventID)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	var out []string
	id := ""
	for _, line := range strings.Split(string(body), "\n") {
		if v, ok := strings.CutPrefix(line, "id: "); ok {
			id = v
		}
		if v, ok := strings.CutPrefix(line, "data: "); ok {
			var change store.VersionChange
			if err := json.Unmarshal([]byte(v), &change); err != nil {
				t.Fatal(err)
			}
			out = append(out, id+":"+change.ContractID)
		}
	}
	return out
}

func TestUpgradesSSEFilters(t *testing.T) {
	base, a, b := upgradeFilterServer(t)
	tests := []struct {
		name        string
		query       string
		lastEventID string
		want        []string
	}{
		{"no filter", "", "", []string{"10:" + a, "15:" + b, "20:" + a, "25:" + b, "30:" + a}},
		{"one contract", "contract=" + a, "", []string{"10:" + a, "20:" + a, "30:" + a}},
		{"contract list", "contract=" + b + "," + a, "", []string{"10:" + a, "15:" + b, "20:" + a, "25:" + b, "30:" + a}},
		// 10: created declaring 41; 20: no change; 25: inferred none -> partial; 30: declaration dropped.
		{"sep", "sep=41", "", []string{"10:" + a, "25:" + b, "30:" + a}},
		{"sep and contract", "sep=41&contract=" + a, "", []string{"10:" + a, "30:" + a}},
		{"sep nothing changed", "sep=46", "", nil},
		{"since with filter", "sep=41&since=10", "", []string{"25:" + b, "30:" + a}},
		{"Last-Event-ID resumes a filtered stream", "contract=" + a, "20", []string{"30:" + a}},
		{"Last-Event-ID wins over since with a filter", "sep=41&since=0", "25", []string{"30:" + a}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			url := base + "/v1/events/upgrades"
			if tc.query != "" {
				url += "?" + tc.query
			}
			if got := streamIDs(t, url, tc.lastEventID); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("events = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestUpgradesSSERejectsInvalidFilters(t *testing.T) {
	base, a, _ := upgradeFilterServer(t)
	many := strings.TrimSuffix(strings.Repeat(a+",", store.MaxLookupIDs+1), ",")
	for name, query := range map[string]string{
		"unknown parameter":  "contracts=" + a,
		"empty contract":     "contract=",
		"repeated contract":  "contract=" + a + "&contract=" + a,
		"invalid contract":   "contract=CNOTACONTRACT",
		"too many contracts": "contract=" + many,
		"invalid sep":        "sep=41,abc",
		"zero sep":           "sep=0",
		"leading zero sep":   "sep=041",
		"invalid since":      "since=-1&sep=41",
	} {
		t.Run(name, func(t *testing.T) {
			resp, err := http.Get(base + "/v1/events/upgrades?" + query)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("status %d, want 400", resp.StatusCode)
			}
			if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
				t.Fatalf("Content-Type %q: the error must be sent before the stream starts", ct)
			}
			var body struct {
				Error struct{ Code string } `json:"error"`
			}
			if err := json.NewDecoder(resp.Body).Decode(&body); err != nil || body.Error.Code != "bad_request" {
				t.Fatalf("body code %q, err %v", body.Error.Code, err)
			}
		})
	}
}
