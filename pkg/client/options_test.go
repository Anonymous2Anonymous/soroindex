package client

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// recorder is a test server that answers every request with fixed JSON and
// records what it received, so a test can assert on the request the client
// actually sent.
type recorder struct {
	mu   sync.Mutex
	reqs []*http.Request
}

func (rc *recorder) last(t *testing.T) *http.Request {
	t.Helper()
	rc.mu.Lock()
	defer rc.mu.Unlock()
	if len(rc.reqs) == 0 {
		t.Fatal("server received no request")
	}
	return rc.reqs[len(rc.reqs)-1]
}

func newRecorder(t *testing.T, h func(w http.ResponseWriter, r *http.Request)) (*recorder, *httptest.Server) {
	t.Helper()
	rc := &recorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rc.mu.Lock()
		rc.reqs = append(rc.reqs, r.Clone(context.Background()))
		rc.mu.Unlock()
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	return rc, srv
}

func TestWithNetworkAddsNetworkQuery(t *testing.T) {
	rc, srv := newRecorder(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"status":"ok","network":"mainnet"}`))
	})
	c := NewClient(srv.URL, WithNetwork("mainnet"))
	if _, err := c.GetHealth(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := rc.last(t).URL.Query().Get("network"); got != "mainnet" {
		t.Fatalf("network query = %q, want mainnet", got)
	}
}

func TestWithHTTPClientIsUsed(t *testing.T) {
	_, srv := newRecorder(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	used := false
	hc := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		used = true
		return http.DefaultTransport.RoundTrip(r)
	})}
	c := NewClient(srv.URL, WithHTTPClient(hc), WithTimeout(5*time.Second))
	if _, err := c.GetHealth(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !used {
		t.Fatal("custom HTTP client was not used")
	}
	if hc.Timeout != 5*time.Second {
		t.Fatalf("WithTimeout after WithHTTPClient: timeout = %v, want 5s", hc.Timeout)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestETagConditionalRequests(t *testing.T) {
	const etag = `"v1"`
	rc, srv := newRecorder(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		_, _ = w.Write([]byte(`{"status":"ok","network":"testnet","last_ledger":7}`))
	})
	c := NewClient(srv.URL)
	first, err := c.GetHealth(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// The second request sends the cached ETag and decodes the cached body
	// from the 304.
	second, err := c.GetHealth(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := rc.last(t).Header.Get("If-None-Match"); got != etag {
		t.Fatalf("If-None-Match = %q, want %q", got, etag)
	}
	if second.LastLedger != first.LastLedger || second.LastLedger != 7 {
		t.Fatalf("304 body = %+v, want the cached %+v", second, first)
	}
}

func TestWithETagWithoutCachedBodyIsAnError(t *testing.T) {
	_, srv := newRecorder(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotModified)
	})
	c := NewClient(srv.URL, WithETag(`"stale"`))
	if _, err := c.GetHealth(context.Background()); err == nil || !strings.Contains(err.Error(), "304") {
		t.Fatalf("err = %v, want an HTTP 304 error", err)
	}
}

func TestWithLastEventIDTakesPrecedenceOverSince(t *testing.T) {
	rc, srv := newRecorder(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("id: 12\ndata: {\"contract_id\":\"C1\",\"ledger\":12}\n\n"))
	})
	c := NewClient(srv.URL, WithLastEventID("11"))
	var got []VersionChange
	err := c.UpgradesStream(context.Background(), 5, func(v VersionChange) error {
		got = append(got, v)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	req := rc.last(t)
	if h := req.Header.Get("Last-Event-ID"); h != "11" {
		t.Fatalf("Last-Event-ID = %q, want 11", h)
	}
	if s := req.URL.Query().Get("since"); s != "" {
		t.Fatalf("since = %q sent alongside Last-Event-ID", s)
	}
	if len(got) != 1 || got[0].Ledger != 12 {
		t.Fatalf("events = %+v", got)
	}
}

func TestUpgradesStreamFilteredSendsFilters(t *testing.T) {
	rc, srv := newRecorder(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("id: 30\ndata: {\"contract_id\":\"C1\",\"ledger\":30}\n\n"))
	})
	c := NewClient(srv.URL, WithLastEventID("25"))
	var got []VersionChange
	err := c.UpgradesStreamFiltered(context.Background(), 0, UpgradeFilter{Contracts: []string{"CA", "CB"}, SEPs: []int{41, 46}}, func(v VersionChange) error {
		got = append(got, v)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	req := rc.last(t)
	q := req.URL.Query()
	if q.Get("contract") != "CA,CB" || q.Get("sep") != "41,46" {
		t.Fatalf("query = %q, want contract=CA,CB and sep=41,46", req.URL.RawQuery)
	}
	if h := req.Header.Get("Last-Event-ID"); h != "25" {
		t.Fatalf("Last-Event-ID = %q: a resumed stream must keep its filters and its position", h)
	}
	if len(got) != 1 || got[0].Ledger != 30 {
		t.Fatalf("events = %+v", got)
	}

	// The zero filter adds no parameters.
	c = NewClient(srv.URL)
	if err := c.UpgradesStreamFiltered(context.Background(), 0, UpgradeFilter{}, func(VersionChange) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if raw := rc.last(t).URL.RawQuery; raw != "" {
		t.Fatalf("zero filter sent query %q", raw)
	}
}

func TestUpgradesStreamErrors(t *testing.T) {
	t.Run("API error shape", func(t *testing.T) {
		_, srv := newRecorder(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"code":"rate_limited","message":"request limit exceeded"}}`))
		})
		err := NewClient(srv.URL).UpgradesStream(context.Background(), 0, func(VersionChange) error { return nil })
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.Code != "rate_limited" {
			t.Fatalf("err = %v, want APIError rate_limited", err)
		}
		if apiErr.Error() != "rate_limited: request limit exceeded" {
			t.Fatalf("Error() = %q", apiErr.Error())
		}
	})
	t.Run("non-JSON error body", func(t *testing.T) {
		_, srv := newRecorder(t, func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "bad gateway", http.StatusBadGateway)
		})
		err := NewClient(srv.URL).UpgradesStream(context.Background(), 0, func(VersionChange) error { return nil })
		if err == nil || !strings.Contains(err.Error(), "HTTP 502") {
			t.Fatalf("err = %v, want HTTP 502", err)
		}
	})
	t.Run("handler error stops the stream", func(t *testing.T) {
		_, srv := newRecorder(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("data: {\"ledger\":1}\n\ndata: {\"ledger\":2}\n\n"))
		})
		stop := errors.New("stop")
		calls := 0
		err := NewClient(srv.URL).UpgradesStream(context.Background(), 3, func(VersionChange) error {
			calls++
			return stop
		})
		if !errors.Is(err, stop) || calls != 1 {
			t.Fatalf("err = %v after %d calls, want stop after 1", err, calls)
		}
	})
}

func TestIteratorPagesExposeCurrentPage(t *testing.T) {
	srv := testServer(t)
	defer srv.Close()
	c := NewClient(srv.URL)
	ctx := context.Background()

	ci := c.ContractsIterator(ctx, ContractsFilter{Limit: 1})
	if ci.Page() != nil {
		t.Fatal("contracts iterator has a page before Next")
	}
	if ci.Next() && ci.Page() == nil {
		t.Fatal("contracts iterator: Next true but Page nil")
	}

	si := c.SEPsIterator(ctx, SEPsFilter{})
	if si.Page() != nil {
		t.Fatal("SEPs iterator has a page before Next")
	}
	if si.Next() && si.Page() == nil {
		t.Fatal("SEPs iterator: Next true but Page nil")
	}

	hi := c.HistoryIterator(ctx, "CDLZFC3SYJYDZT7K67VZ75HPJVIEUVNIXF47ZG2FB2RMQQVU2HHGCYSC", 0)
	if hi.Page() != nil {
		t.Fatal("history iterator has a page before Next")
	}
	if hi.Next() && hi.Page() == nil {
		t.Fatal("history iterator: Next true but Page nil")
	}
}
