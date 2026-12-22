package store

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/stellar/go-stellar-sdk/strkey"
)

// The sac_asset filter and the SAC breakdown in Stats (#275).

// strkeyAccount returns a valid G... account strkey that differs by n.
func strkeyAccount(t *testing.T, n byte) string {
	t.Helper()
	var raw [32]byte
	raw[31] = n
	id, err := strkey.Encode(strkey.VersionByteAccountID, raw[:])
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestParseSACAsset(t *testing.T) {
	issuer := strkeyAccount(t, 1)
	tests := []struct {
		name  string
		input string
		bad   bool
	}{
		{name: "native", input: "native"},
		{name: "a four-character code", input: "USDC:" + issuer},
		{name: "a one-character code", input: "X:" + issuer},
		{name: "a twelve-character code", input: "ABCDEFGHIJ12:" + issuer},
		{name: "lowercase letters are part of a code", input: "yUSDC:" + issuer},
		{name: "empty", input: "", bad: true},
		// Matching is exact, so a second spelling of native is not accepted.
		{name: "native in capitals", input: "NATIVE", bad: true},
		{name: "a code without an issuer", input: "USDC", bad: true},
		{name: "an empty issuer", input: "USDC:", bad: true},
		{name: "an empty code", input: ":" + issuer, bad: true},
		{name: "a thirteen-character code", input: "ABCDEFGHIJ123:" + issuer, bad: true},
		{name: "a code with a hyphen", input: "US-D:" + issuer, bad: true},
		{name: "a code with a non-ASCII letter", input: "USDÇ:" + issuer, bad: true},
		{name: "an issuer that is not a strkey", input: "USDC:GA", bad: true},
		{name: "a contract strkey as issuer", input: "USDC:" + strkeyContract(t, 1), bad: true},
		{name: "a second colon", input: "USDC:" + issuer + ":x", bad: true},
		{name: "surrounding space", input: " native", bad: true},
		{name: "over the length cap", input: strings.Repeat("A", 200), bad: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseSACAsset(tt.input)
			if tt.bad {
				if !errors.Is(err, ErrBadQuery) {
					t.Errorf("ParseSACAsset(%q) = %q, %v; want ErrBadQuery", tt.input, got, err)
				}
				return
			}
			if err != nil || got != tt.input {
				t.Errorf("ParseSACAsset(%q) = %q, %v; want the input back", tt.input, got, err)
			}
		})
	}
}

// sacFixture holds the contracts sacStore writes.
type sacFixture struct {
	native, usdc, eurc, aqua, unnamed, archived, wasm string
	issuer1, issuer2                                  string
}

// sacStore writes five live SACs (native, two assets of issuer1, one of
// issuer2 and one whose name was never recorded), an archived SAC of
// issuer2 and a Wasm contract, and returns a read-only store over them.
func sacStore(t *testing.T) (*Store, sacFixture) {
	t.Helper()
	f := sacFixture{
		native: strkeyContract(t, 1), usdc: strkeyContract(t, 2), eurc: strkeyContract(t, 3),
		aqua: strkeyContract(t, 4), unnamed: strkeyContract(t, 5), archived: strkeyContract(t, 6),
		wasm:    strkeyContract(t, 7),
		issuer1: strkeyAccount(t, 1), issuer2: strkeyAccount(t, 2),
	}
	s, path := openTest(t)
	ctx := context.Background()
	tx, err := s.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []ContractRow{
		{ID: f.native, Kind: "sac", SACAsset: "native"},
		{ID: f.usdc, Kind: "sac", SACAsset: "USDC:" + f.issuer1},
		{ID: f.eurc, Kind: "sac", SACAsset: "EURC:" + f.issuer1},
		{ID: f.aqua, Kind: "sac", SACAsset: "AQUA:" + f.issuer2},
		{ID: f.unnamed, Kind: "sac"},
		{ID: f.archived, Kind: "sac", SACAsset: "OLD:" + f.issuer2, Archived: true},
		{ID: f.wasm, Kind: "wasm", CurrentWasmHash: strings.Repeat("a", 64)},
	} {
		c.UpdatedLedger = 100
		if err := tx.UpsertContract(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.SetLastLedger(ctx, 100); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	ro, err := Open(ctx, path, Options{Passphrase: testnet, ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ro.Close() })
	return ro, f
}

func contractIDs(p Page) []string {
	ids := make([]string, 0, len(p.Contracts))
	for _, c := range p.Contracts {
		ids = append(ids, c.ID)
	}
	return ids
}

func TestContractsFilterBySACAsset(t *testing.T) {
	s, f := sacStore(t)
	ctx := context.Background()
	yes := true

	tests := []struct {
		name     string
		filter   Filter
		want     []string
		wantTier string
	}{
		{name: "native alone, with the tier defaulted to protocol", filter: Filter{SACAsset: "native"}, want: []string{f.native}, wantTier: "protocol"},
		{name: "an issued asset with the tier named", filter: Filter{Tier: "protocol", SACAsset: "USDC:" + f.issuer1}, want: []string{f.usdc}, wantTier: "protocol"},
		{name: "an archived SAC is not live", filter: Filter{SACAsset: "OLD:" + f.issuer2}, want: []string{}, wantTier: "protocol"},
		{name: "an archived SAC is listed when asked for", filter: Filter{SACAsset: "OLD:" + f.issuer2, Archived: &yes}, want: []string{f.archived}, wantTier: "protocol"},
		// Asset codes are case sensitive on Stellar: usdc is another asset.
		{name: "a code in another case is another asset", filter: Filter{SACAsset: "usdc:" + f.issuer1}, want: []string{}, wantTier: "protocol"},
		{name: "an asset with no SAC is an empty page", filter: Filter{SACAsset: "NONE:" + f.issuer1}, want: []string{}, wantTier: "protocol"},
		{name: "kind=sac agrees", filter: Filter{Kind: "sac", SACAsset: "native"}, want: []string{f.native}, wantTier: "protocol"},
		{name: "kind=wasm excludes every SAC", filter: Filter{Kind: "wasm", SACAsset: "native"}, want: []string{}, wantTier: "protocol"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.filter.Limit = 50
			page, err := s.Contracts(ctx, tt.filter)
			if err != nil {
				t.Fatalf("Contracts: %v", err)
			}
			if got := contractIDs(page); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("contracts = %v, want %v", got, tt.want)
			}
			if page.Tier != tt.wantTier {
				t.Errorf("tier = %q, want %q", page.Tier, tt.wantTier)
			}
		})
	}

	for _, tier := range []string{"declared", "inferred", "verified"} {
		t.Run("tier "+tier+" is a bad query, not an empty page", func(t *testing.T) {
			_, err := s.Contracts(ctx, Filter{Tier: tier, SACAsset: "native", Limit: 50})
			if !errors.Is(err, ErrBadQuery) || !strings.Contains(err.Error(), "protocol") {
				t.Errorf("error = %v, want ErrBadQuery naming the protocol tier", err)
			}
		})
	}
	t.Run("a malformed asset is a bad query", func(t *testing.T) {
		if _, err := s.Contracts(ctx, Filter{SACAsset: "USDC:GA", Limit: 50}); !errors.Is(err, ErrBadQuery) {
			t.Errorf("error = %v, want ErrBadQuery", err)
		}
	})
	t.Run("without the filter the protocol tier lists every live SAC", func(t *testing.T) {
		page, err := s.Contracts(ctx, Filter{Tier: "protocol", Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		if got := len(page.Contracts); got != 5 {
			t.Errorf("live SACs = %d, want 5", got)
		}
	})
}

func TestStatsBreaksDownLiveSACs(t *testing.T) {
	s, f := sacStore(t)
	d, err := s.Stats(context.Background(), "testnet", map[int]string{41: "current"})
	if err != nil {
		t.Fatal(err)
	}
	want := SACBreakdown{
		Native: 1, Issued: 3, Unknown: 1,
		TopIssuers: []SACIssuer{{Issuer: f.issuer1, Contracts: 2}, {Issuer: f.issuer2, Contracts: 1}},
	}
	if !reflect.DeepEqual(d.SAC, want) {
		t.Errorf("sac = %+v, want %+v", d.SAC, want)
	}
	if sum := d.SAC.Native + d.SAC.Issued + d.SAC.Unknown; sum != d.Adoption.LiveSAC {
		t.Errorf("native+issued+unknown = %d, want adoption.LiveSAC %d", sum, d.Adoption.LiveSAC)
	}
}

func TestStatsSACBreakdownOfAnEmptyIndex(t *testing.T) {
	s, _ := openTest(t)
	d, err := s.Stats(context.Background(), "testnet", map[int]string{})
	if err != nil {
		t.Fatal(err)
	}
	if d.SAC.Native != 0 || d.SAC.Issued != 0 || d.SAC.Unknown != 0 {
		t.Errorf("sac = %+v, want zero counts", d.SAC)
	}
	b, err := json.Marshal(d.SAC)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"top_issuers":[]`) {
		t.Errorf("sac = %s, want top_issuers as an empty array, not null", b)
	}
}

func TestStatsRanksAtMostTopSACIssuers(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()
	tx, err := s.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Issuer 12 has two SACs, so it ranks first; the rest tie on one and
	// are ordered by issuer, which cuts the last two at the cap.
	n := byte(1)
	add := func(asset string) {
		t.Helper()
		if err := tx.UpsertContract(ctx, ContractRow{ID: strkeyContract(t, n), Kind: "sac", SACAsset: asset, UpdatedLedger: 100}); err != nil {
			t.Fatal(err)
		}
		n++
	}
	issuers := make([]string, 0, TopSACIssuers+2)
	for i := byte(1); i <= TopSACIssuers+2; i++ {
		issuers = append(issuers, strkeyAccount(t, i))
		add("TOK:" + strkeyAccount(t, i))
	}
	top := strkeyAccount(t, TopSACIssuers+2)
	add("TWO:" + top)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	d, err := s.Stats(ctx, "testnet", map[int]string{})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.SAC.TopIssuers) != TopSACIssuers {
		t.Fatalf("top issuers = %d, want the cap %d", len(d.SAC.TopIssuers), TopSACIssuers)
	}
	if got := d.SAC.TopIssuers[0]; got.Issuer != top || got.Contracts != 2 {
		t.Errorf("first issuer = %+v, want %s with 2", got, top)
	}
	rest := make([]string, 0, TopSACIssuers-1)
	for _, is := range d.SAC.TopIssuers[1:] {
		if is.Contracts != 1 {
			t.Errorf("issuer %s has %d contracts, want 1", is.Issuer, is.Contracts)
		}
		rest = append(rest, is.Issuer)
	}
	others := append([]string(nil), issuers[:TopSACIssuers+1]...)
	slices.Sort(others)
	if !reflect.DeepEqual(rest, others[:TopSACIssuers-1]) {
		t.Errorf("tied issuers = %v, want the first %d by issuer: %v", rest, TopSACIssuers-1, others[:TopSACIssuers-1])
	}
	if d.SAC.Issued != TopSACIssuers+3 {
		t.Errorf("issued = %d, want every issued SAC (%d), not only the ranked ones", d.SAC.Issued, TopSACIssuers+3)
	}
}
