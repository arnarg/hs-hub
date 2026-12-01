package discovery_test

import (
	"context"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/arnarg/hs-hub/internal/discovery"
	"github.com/arnarg/hs-hub/internal/discovery/discoverytest"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func TestPreferredAddr(t *testing.T) {
	got, ok := discovery.PreferredAddr([]netip.Addr{netip.MustParseAddr("fd7a:115c:a1e0::1"), netip.MustParseAddr("100.64.0.1")})
	if !ok || got != netip.MustParseAddr("100.64.0.1") {
		t.Fatalf("PreferredAddr = %v, %v", got, ok)
	}
	got, ok = discovery.PreferredAddr([]netip.Addr{netip.MustParseAddr("fd7a:115c:a1e0::1")})
	if !ok || !got.Is6() {
		t.Fatalf("PreferredAddr IPv6 only = %v, %v", got, ok)
	}
	if _, ok := discovery.PreferredAddr(nil); ok {
		t.Fatal("PreferredAddr(nil) succeeded")
	}
}

func TestNodesSortedAndCarryManifest(t *testing.T) {
	peers := &discoverytest.Peers{List: []discovery.Peer{
		discoverytest.Peer("n2", "zeta", "100.64.0.2", "", "tag:server"),
		discoverytest.Peer("n1", "alpha", "100.64.0.1", "", "tag:server"),
	}}
	f := &discoverytest.Fetcher{}
	metrics := []discovery.MetricsEndpoint{{Job: "node", Port: 9100}}
	f.Serve("100.64.0.1", discovery.Manifest{Services: []string{"a.example.com"}, Metrics: metrics})
	f.Serve("100.64.0.2", discovery.Manifest{Services: []string{}})

	tr, err := discovery.New(discovery.Config{Tag: "tag:server", Grace: time.Minute}, peers, f, quiet)
	if err != nil {
		t.Fatal(err)
	}
	if err := tr.Update(context.Background()); err != nil {
		t.Fatal(err)
	}

	nodes := tr.Nodes()
	if len(nodes) != 2 || nodes[0].ID != "n1" || nodes[1].ID != "n2" {
		t.Fatalf("nodes = %+v", nodes)
	}
	if !slices.Equal(nodes[0].Services, []string{"a.example.com"}) || !slices.Equal(nodes[0].Metrics, metrics) {
		t.Fatalf("alpha = %+v", nodes[0])
	}
}

// State files written before manifests had metrics must still load.
func TestLoadsStateWithoutMetrics(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	old := `{"nLab": {"hostName": "lab", "ips": ["100.64.0.1"], "names": ["reader.example.com"], "lastOK": "2026-01-01T00:00:00Z"}}`
	if err := os.WriteFile(path, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 1, 1, 0, 1, 0, 0, time.UTC)
	tr, err := discovery.New(discovery.Config{
		Tag:       "tag:server",
		Grace:     10 * time.Minute,
		StatePath: path,
		Now:       func() time.Time { return now },
	}, &discoverytest.Peers{}, &discoverytest.Fetcher{}, quiet)
	if err != nil {
		t.Fatal(err)
	}
	// The node left the tailnet but is within its grace period.
	if err := tr.Update(context.Background()); err != nil {
		t.Fatal(err)
	}

	nodes := tr.Nodes()
	if len(nodes) != 1 || nodes[0].ID != "nLab" || !slices.Equal(nodes[0].Services, []string{"reader.example.com"}) {
		t.Fatalf("nodes = %+v", nodes)
	}
}
