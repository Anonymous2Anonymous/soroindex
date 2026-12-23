package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/stellar/go-stellar-sdk/strkey"

	"github.com/Soroban-CII/soroindex/internal/store"
)

// The sac_asset filter on /v1/contracts and the SAC breakdown in /v1/stats
// (#275).

func accountID(t *testing.T, n byte) string {
	t.Helper()
	var raw [32]byte
	raw[31] = n
	id, err := strkey.Encode(strkey.VersionByteAccountID, raw[:])
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// sacServer serves four live SACs (native, USDC and EURC of one issuer, and
// one whose name was never recorded) and a Wasm contract that declares
// SEP-41. It returns the server, the contract IDs in that order, and the
// issuer.
func sacServer(t *testing.T) (*Server, []string, string) {
	t.Helper()
	native, usdc, eurc, unnamed, plain := catalogID(t, 1), catalogID(t, 2), catalogID(t, 3), catalogID(t, 4), catalogID(t, 5)
	issuer := accountID(t, 1)
	hash := fmt.Sprintf("%064x", 1)
	ro := apiStore(t, func(w *store.Store) {
		ctx := context.Background()
		tx, err := w.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range []store.ContractRow{
			{ID: native, Kind: "sac", SACAsset: "native"},
			{ID: usdc, Kind: "sac", SACAsset: "USDC:" + issuer},
			{ID: eurc, Kind: "sac", SACAsset: "EURC:" + issuer},
			{ID: unnamed, Kind: "sac"},
			{ID: plain, Kind: "wasm", CurrentWasmHash: hash},
		} {
			c.UpdatedLedger = 100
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
	s, err := New(Options{Store: ro, Network: "testnet", RPC: tip{sequence: 103}, Rulesets: map[int]string{41: "current"}})
	if err != nil {
		t.Fatal(err)
	}
	return s, []string{native, usdc, eurc, unnamed, plain}, issuer
}

func TestContractsFilterBySACAsset(t *testing.T) {
	s, ids, issuer := sacServer(t)
	native, usdc := ids[0], ids[1]

	for _, tt := range []struct {
		name  string
		query string
		want  []string
	}{
		{"native, with the tier defaulted to protocol", "sac_asset=native", []string{native}},
		{"an issued asset with the tier named", "tier=protocol&sac_asset=" + url.QueryEscape("USDC:"+issuer), []string{usdc}},
		{"the colon need not be escaped", "sac_asset=USDC:" + issuer, []string{usdc}},
		{"an asset with no SAC is an empty page", "sac_asset=" + url.QueryEscape("NONE:"+issuer), []string{}},
		{"kind=wasm leaves nothing", "kind=wasm&sac_asset=native", []string{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := serve(t, s, "/v1/contracts?"+tt.query)
			if w.Code != 200 {
				t.Fatalf("status = %d: %s", w.Code, w.Body.String())
			}
			var page store.Page
			if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
				t.Fatal(err)
			}
			got := make([]string, 0, len(page.Contracts))
			for _, c := range page.Contracts {
				got = append(got, c.ID)
			}
			if !reflect.DeepEqual(got, tt.want) || page.Tier != "protocol" {
				t.Errorf("contracts = %v in tier %q, want %v in protocol", got, page.Tier, tt.want)
			}
		})
	}

	for _, tt := range []struct {
		name, query, message string
	}{
		{"a malformed asset", "sac_asset=USDC:GA", "sac_asset must be native or CODE:ISSUER"},
		{"an asset code that is too long", "sac_asset=" + url.QueryEscape("ABCDEFGHIJKLM:"+issuer), "sac_asset must be native or CODE:ISSUER"},
		{"another spelling of native", "sac_asset=Native", "sac_asset must be native or CODE:ISSUER"},
		{"the declared tier", "tier=declared&sac_asset=native", "sac_asset applies to tier=protocol only"},
		{"the inferred tier", "tier=inferred&sac_asset=native", "sac_asset applies to tier=protocol only"},
		{"the verified tier", "tier=verified&sac_asset=native", "sac_asset applies to tier=protocol only"},
		{"an empty value", "sac_asset=", ""},
		{"a repeated value", "sac_asset=native&sac_asset=native", ""},
		{"combined with ids", "ids=" + native + "&sac_asset=native", "ids cannot be combined with other parameters"},
	} {
		t.Run(tt.name+" is a bad request", func(t *testing.T) {
			code, errCode, message := errorBody(t, s, "/v1/contracts?"+tt.query)
			if code != 400 || errCode != "bad_request" {
				t.Fatalf("status = %d %s, want 400 bad_request", code, errCode)
			}
			if tt.message != "" && message != tt.message {
				t.Errorf("message = %q, want %q", message, tt.message)
			}
			if strings.Contains(message, "USDC:GA") || strings.Contains(message, "Native") {
				t.Errorf("message %q echoes the raw input", message)
			}
		})
	}
}

func TestStatsServesTheSACBreakdown(t *testing.T) {
	s, _, issuer := sacServer(t)
	w := serve(t, s, "/v1/stats")
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var d store.Statistics
	if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	want := store.SACBreakdown{Native: 1, Issued: 2, Unknown: 1, TopIssuers: []store.SACIssuer{{Issuer: issuer, Contracts: 2}}}
	if !reflect.DeepEqual(d.SAC, want) {
		t.Errorf("sac = %+v, want %+v", d.SAC, want)
	}
	if d.SAC.Native+d.SAC.Issued+d.SAC.Unknown != d.Adoption.LiveSAC {
		t.Errorf("sac buckets %+v do not add up to adoption.LiveSAC %d", d.SAC, d.Adoption.LiveSAC)
	}
}
