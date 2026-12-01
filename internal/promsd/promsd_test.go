package promsd

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/arnarg/hs-hub/internal/discovery"
	"github.com/arnarg/hs-hub/internal/discovery/discoverytest"
)

type env struct {
	t       *testing.T
	out     string
	peers   *discoverytest.Peers
	fetcher *discoverytest.Fetcher
	clock   time.Time
	logs    bytes.Buffer
}

func newEnv(t *testing.T) *env {
	return &env{
		t:       t,
		out:     filepath.Join(t.TempDir(), "targets.json"),
		peers:   &discoverytest.Peers{},
		fetcher: &discoverytest.Fetcher{},
		clock:   time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}
}

func (e *env) sd() *SD {
	e.t.Helper()
	log := slog.New(slog.NewTextHandler(&e.logs, nil))
	tr, err := discovery.New(discovery.Config{
		Tag:   "tag:server",
		Grace: 10 * time.Minute,
		Now:   func() time.Time { return e.clock },
	}, e.peers, e.fetcher, log)
	if err != nil {
		e.t.Fatal(err)
	}
	sd, err := New(Config{OutputPath: e.out}, tr, log)
	if err != nil {
		e.t.Fatal(err)
	}
	return sd
}

func (e *env) round(sd *SD) {
	e.t.Helper()
	if err := sd.Round(context.Background()); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) targets() []TargetGroup {
	e.t.Helper()
	b, err := os.ReadFile(e.out)
	if err != nil {
		e.t.Fatal(err)
	}
	var groups []TargetGroup
	if err := json.Unmarshal(b, &groups); err != nil {
		e.t.Fatalf("targets file is not valid JSON: %v\n%s", err, b)
	}
	return groups
}

func group(target, job, instance, path string) TargetGroup {
	return TargetGroup{
		Targets: []string{target},
		Labels:  map[string]string{"job": job, "instance": instance, "__metrics_path__": path},
	}
}

func TestRoundWritesTargetsForTaggedNodes(t *testing.T) {
	e := newEnv(t)
	e.peers.List = []discovery.Peer{
		discoverytest.Peer("n1", "terra", "100.64.0.1", "fd7a:115c:a1e0::1", "tag:server"),
		discoverytest.Peer("n2", "sky", "", "fd7a:115c:a1e0::2", "tag:server"),
		discoverytest.Peer("n3", "laptop", "100.64.0.3", "", "tag:other"),
	}
	e.fetcher.Serve("100.64.0.1", discovery.Manifest{Metrics: []discovery.MetricsEndpoint{
		{Job: "node", Port: 9100},
		{Job: "app", Port: 9200, Path: "/stats"},
	}})
	e.fetcher.Serve("fd7a:115c:a1e0::2", discovery.Manifest{
		Services: []string{"sky.example.com"},
		Metrics:  []discovery.MetricsEndpoint{{Job: "node", Port: 9100}},
	})
	e.fetcher.Serve("100.64.0.3", discovery.Manifest{Metrics: []discovery.MetricsEndpoint{{Job: "node", Port: 9100}}})

	e.round(e.sd())

	want := []TargetGroup{
		group("100.64.0.1:9200", "app", "terra", "/stats"),
		group("[fd7a:115c:a1e0::2]:9100", "node", "sky", "/metrics"),
		group("100.64.0.1:9100", "node", "terra", "/metrics"),
	}
	if got := e.targets(); !reflect.DeepEqual(got, want) {
		t.Fatalf("targets = %+v\nwant %+v", got, want)
	}
}

func TestEmptyTailnetWritesEmptyArray(t *testing.T) {
	e := newEnv(t)
	e.round(e.sd())

	b, err := os.ReadFile(e.out)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "[]\n" {
		t.Fatalf("targets file = %q, want %q", b, "[]\n")
	}
}

func TestRejectsInvalidEndpoints(t *testing.T) {
	e := newEnv(t)
	e.peers.List = []discovery.Peer{discoverytest.Peer("n1", "terra", "100.64.0.1", "", "tag:server")}
	e.fetcher.Serve("100.64.0.1", discovery.Manifest{Metrics: []discovery.MetricsEndpoint{
		{Job: "node", Port: 9100},
		{Job: "node", Port: 9101},              // duplicate job
		{Job: "", Port: 9102},                  // no job
		{Job: "1st", Port: 9103},               // starts with a digit
		{Job: "a b", Port: 9104},               // space
		{Job: "zero", Port: 0},                 // invalid port
		{Job: "big", Port: 70000},              // invalid port
		{Job: "rel", Port: 9105, Path: "m"},    // relative path
		{Job: "q", Port: 9106, Path: "/m?x=1"}, // query
	}})
	sd := e.sd()
	e.round(sd)

	want := []TargetGroup{group("100.64.0.1:9100", "node", "terra", "/metrics")}
	if got := e.targets(); !reflect.DeepEqual(got, want) {
		t.Fatalf("targets = %+v\nwant %+v", got, want)
	}

	// Rejections are logged once, not every round.
	e.round(sd)
	if n := strings.Count(e.logs.String(), "rejecting metrics endpoint"); n != 8 {
		t.Fatalf("logged %d rejections, want 8:\n%s", n, e.logs.String())
	}
}

func TestUnreachableNodeKeptUntilGraceExpires(t *testing.T) {
	e := newEnv(t)
	e.peers.List = []discovery.Peer{discoverytest.Peer("n1", "terra", "100.64.0.1", "", "tag:server")}
	e.fetcher.Serve("100.64.0.1", discovery.Manifest{Metrics: []discovery.MetricsEndpoint{{Job: "node", Port: 9100}}})
	sd := e.sd()
	e.round(sd)

	// Prometheus keeps scraping it, so `up` drops to 0 and can alert.
	e.fetcher.Down("100.64.0.1")
	e.clock = e.clock.Add(9 * time.Minute)
	e.round(sd)
	if got := e.targets(); len(got) != 1 {
		t.Fatalf("within grace: targets = %+v", got)
	}

	e.clock = e.clock.Add(2 * time.Minute)
	e.round(sd)
	if got := e.targets(); len(got) != 0 {
		t.Fatalf("after grace: targets = %+v, want none", got)
	}
}

func TestTargetsFileNotRewrittenNeedlessly(t *testing.T) {
	e := newEnv(t)
	e.peers.List = []discovery.Peer{discoverytest.Peer("n1", "terra", "100.64.0.1", "", "tag:server")}
	e.fetcher.Serve("100.64.0.1", discovery.Manifest{Metrics: []discovery.MetricsEndpoint{{Job: "node", Port: 9100}}})
	sd := e.sd()
	e.round(sd)

	before, err := os.Stat(e.out)
	if err != nil {
		t.Fatal(err)
	}
	e.round(sd)
	after, err := os.Stat(e.out)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, after) {
		t.Fatal("unchanged targets were rewritten")
	}
}
