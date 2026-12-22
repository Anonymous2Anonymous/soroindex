package api

import (
	"bytes"
	"encoding/csv"
	"net/http"
	"strings"

	"github.com/Soroban-CII/soroindex/internal/store"
)

// csvContentType is the media type of a CSV listing: RFC 4180 text in UTF-8
// whose first row names the columns (RFC 4180 section 3 defines the header
// parameter).
const csvContentType = "text/csv; charset=utf-8; header=present"

// wantsCSV reports whether the request's Accept header prefers text/csv to
// application/json. JSON stays the default: CSV is chosen only when it has
// the higher quality value, each type taking the value of the most specific
// range that matches it (RFC 9110 section 12.5.1). No Accept header, */*, a
// tie, or a header naming neither type all give JSON.
func wantsCSV(r *http.Request) bool {
	values := r.Header.Values("Accept")
	if len(values) == 0 {
		return false
	}
	return acceptQuality(values, "text", "csv") > acceptQuality(values, "application", "json")
}

// acceptQuality returns the quality, in thousandths, that the Accept field
// values give the media type typ/sub: the q-value of the most specific
// matching range (typ/sub, then typ/*, then */*), or 0 when none matches.
// Media type parameters other than q do not change the match. A range with
// an invalid q-value is ignored, as if it were absent.
func acceptQuality(values []string, typ, sub string) int {
	best, bestRank := 0, -1
	for _, v := range values {
		for _, part := range strings.Split(v, ",") {
			mediaRange, params, _ := strings.Cut(part, ";")
			t, s, ok := strings.Cut(strings.ToLower(strings.TrimSpace(mediaRange)), "/")
			if !ok {
				continue
			}
			rank := -1
			switch {
			case t == typ && s == sub:
				rank = 2
			case t == typ && s == "*":
				rank = 1
			case t == "*" && s == "*":
				rank = 0
			}
			if rank < 0 {
				continue
			}
			q, ok := qValue(params)
			if !ok {
				continue
			}
			if rank > bestRank || (rank == bestRank && q > best) {
				best, bestRank = q, rank
			}
		}
	}
	return best
}

// qValue reads the q parameter from a media range's parameters, in
// thousandths. A range without q has quality 1 (1000).
func qValue(params string) (int, bool) {
	q := 1000
	for _, p := range strings.Split(params, ";") {
		name, value, found := strings.Cut(strings.TrimSpace(p), "=")
		if !found || !strings.EqualFold(strings.TrimSpace(name), "q") {
			continue
		}
		v, ok := parseQValue(strings.TrimSpace(value))
		if !ok {
			return 0, false
		}
		q = v
	}
	return q, true
}

// parseQValue accepts the qvalue grammar of RFC 9110 section 12.4.2:
// "0" followed by up to three decimals, or "1" followed by up to three zeros.
func parseQValue(s string) (int, bool) {
	whole, frac, _ := strings.Cut(s, ".")
	if (whole != "0" && whole != "1") || len(frac) > 3 {
		return 0, false
	}
	n := 0
	for i := 0; i < 3; i++ {
		n *= 10
		if i < len(frac) {
			c := frac[i]
			if c < '0' || c > '9' {
				return 0, false
			}
			n += int(c - '0')
		}
	}
	if whole == "1" {
		if n != 0 {
			return 0, false
		}
		return 1000, true
	}
	return n, true
}

// writeContractsCSV answers a listing with one RFC 4180 row per contract
// under store.ContractCSVHeader, the columns of the CLI's query --csv. Rows
// end in CRLF, as RFC 4180 specifies. When next is set, the following page
// is advertised in a Link header (RFC 8288), because a CSV body has no
// place for next_cursor.
func writeContractsCSV(w http.ResponseWriter, r *http.Request, network string, contracts []store.ContractSummary, tier string, next *string) {
	var body bytes.Buffer
	cw := csv.NewWriter(&body)
	cw.UseCRLF = true
	if err := cw.Write(store.ContractCSVHeader()); err != nil {
		writeError(w, 500, "internal", "cannot encode response")
		return
	}
	for _, c := range contracts {
		if err := cw.Write(store.ContractCSVRecord(c, tier)); err != nil {
			writeError(w, 500, "internal", "cannot encode response")
			return
		}
	}
	cw.Flush()
	if err := cw.Error(); err != nil {
		writeError(w, 500, "internal", "cannot encode response")
		return
	}
	if next != nil {
		w.Header().Set("Link", nextPageLink(r, network, *next))
	}
	w.Header().Set("Content-Type", csvContentType)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body.Bytes()) // connection errors cannot be reported after headers
}

// nextPageLink is the Link field value for the page after this one: this
// request's path and query with cursor replaced by next. The network is
// named explicitly because dispatch removes it from the query handlers see,
// and a server for several networks needs it on every request; a server
// for one network accepts its own name. The target is a relative
// reference, resolved against the request URL, so it holds no host name
// taken from the request.
func nextPageLink(r *http.Request, network, next string) string {
	q := r.URL.Query()
	q.Set("cursor", next)
	q.Set("network", network)
	return "<" + r.URL.Path + "?" + q.Encode() + `>; rel="next"`
}
