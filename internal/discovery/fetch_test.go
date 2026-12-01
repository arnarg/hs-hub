package discovery

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"testing"
	"time"
)

func testServer(t *testing.T, h http.HandlerFunc) (*HTTPFetcher, netip.Addr) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	ap := netip.MustParseAddrPort(srv.Listener.Addr().String())
	return &HTTPFetcher{Port: ap.Port(), Path: "/services.json", Timeout: time.Second}, ap.Addr()
}

func TestHTTPFetcher(t *testing.T) {
	f, addr := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/services.json" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"services": ["reader.example.com", "db.example.com"]}`))
	})

	got, err := f.Fetch(context.Background(), addr)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Services, []string{"reader.example.com", "db.example.com"}) {
		t.Fatalf("got %v", got)
	}
}

func TestHTTPFetcherEmptyManifest(t *testing.T) {
	f, addr := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{}`))
	})
	got, err := f.Fetch(context.Background(), addr)
	if err != nil {
		t.Fatal(err)
	}
	if got.Services == nil || len(got.Services) != 0 || len(got.Metrics) != 0 {
		t.Fatalf("got %#v, want empty non-nil services", got)
	}
}

func TestHTTPFetcherMetrics(t *testing.T) {
	f, addr := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"services": [], "metrics": [{"job": "node", "port": 9100}, {"job": "app", "port": 9200, "path": "/stats"}], "future": true}`))
	})
	got, err := f.Fetch(context.Background(), addr)
	if err != nil {
		t.Fatal(err)
	}
	want := []MetricsEndpoint{{Job: "node", Port: 9100}, {Job: "app", Port: 9200, Path: "/stats"}}
	if !slices.Equal(got.Metrics, want) {
		t.Fatalf("metrics = %+v, want %+v", got.Metrics, want)
	}
}

func TestHTTPFetcherErrors(t *testing.T) {
	for name, h := range map[string]http.HandlerFunc{
		"not found": func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) },
		"bad json":  func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`<html>`)) },
		"wrong type": func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`{"services": "reader.example.com"}`))
		},
		"timeout": func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, addr := testServer(t, h)
			f.Timeout = 200 * time.Millisecond
			if _, err := f.Fetch(context.Background(), addr); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}
