// Package discovery tracks the manifests served by tagged tailnet nodes.
//
// Every node carrying the configured tag serves a manifest over HTTP on the
// tailnet. Each round the tracker lists the tailnet peers through the local
// tailscaled, fetches the manifests of the tagged ones, and keeps each
// node's last good manifest for a grace period after it stops answering.
// What to do with the manifests is up to the consumer (hs-hub, hs-prom-sd).
package discovery

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"net/netip"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/arnarg/hs-hub/internal/atomicfile"
)

// Peer is a node on the tailnet as seen by the local tailscaled.
type Peer struct {
	ID       string
	HostName string
	IPs      []netip.Addr
	Tags     []string
}

// PeerSource lists the nodes on the tailnet, including the local node.
type PeerSource interface {
	Peers(ctx context.Context) ([]Peer, error)
}

// ManifestFetcher fetches the manifest a node serves.
type ManifestFetcher interface {
	Fetch(ctx context.Context, addr netip.Addr) (Manifest, error)
}

// Node is a tagged node and its last good manifest.
type Node struct {
	// ID is the stable node ID.
	ID       string       `json:"-"`
	HostName string       `json:"hostName"`
	IPs      []netip.Addr `json:"ips"`
	// Services is stored as "names", its name before the manifest had
	// other fields, so existing state files still load.
	Services []string          `json:"names"`
	Metrics  []MetricsEndpoint `json:"metrics,omitempty"`
	LastOK   time.Time         `json:"lastOK"`
}

// Config controls which nodes are queried and how long they are kept.
type Config struct {
	// Tag that nodes must carry for their manifest to be fetched.
	Tag string
	// Grace is how long a node's last good manifest is kept after it stops
	// answering or disappears from the tailnet.
	Grace time.Duration
	// Concurrency limits parallel manifest fetches.
	Concurrency int
	// StatePath optionally persists known nodes across restarts.
	StatePath string
	// Now returns the current time. Defaults to time.Now.
	Now func() time.Time
}

// Tracker holds the known nodes.
type Tracker struct {
	cfg     Config
	peers   PeerSource
	fetcher ManifestFetcher
	log     *slog.Logger

	mu        sync.Mutex
	nodes     map[string]*Node // keyed by stable node ID
	lastState []byte
	// failing holds the IDs of tagged nodes whose last fetch failed, so a
	// failure is only logged when a node goes from working to failing.
	failing map[string]struct{}
}

// New creates a tracker, loading persisted state if it exists.
func New(cfg Config, peers PeerSource, fetcher ManifestFetcher, log *slog.Logger) (*Tracker, error) {
	if cfg.Tag == "" {
		return nil, errors.New("tag must be set")
	}
	if cfg.Concurrency <= 0 {
		cfg.Concurrency = 16
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}

	t := &Tracker{
		cfg:     cfg,
		peers:   peers,
		fetcher: fetcher,
		log:     log,
		nodes:   map[string]*Node{},
		failing: map[string]struct{}{},
	}

	if cfg.StatePath != "" {
		b, err := os.ReadFile(cfg.StatePath)
		switch {
		case err == nil:
			if err := json.Unmarshal(b, &t.nodes); err != nil {
				log.Warn("ignoring unreadable state file", "path", cfg.StatePath, "err", err)
				t.nodes = map[string]*Node{}
			} else {
				t.lastState = b
				log.Info("loaded state", "nodes", len(t.nodes))
			}
		case !errors.Is(err, fs.ErrNotExist):
			return nil, fmt.Errorf("reading state file: %w", err)
		}
		for id, n := range t.nodes {
			if n == nil {
				delete(t.nodes, id)
				continue
			}
			n.ID = id
		}
	}

	return t, nil
}

// Update lists the tailnet, fetches manifests from tagged nodes and drops
// nodes that lost the tag or whose grace period ran out.
func (t *Tracker) Update(ctx context.Context) error {
	peers, err := t.peers.Peers(ctx)
	if err != nil {
		// Without a peer list we know nothing new; keep everything as is
		// rather than letting nodes expire.
		return fmt.Errorf("listing peers: %w", err)
	}

	var targets []Peer
	for _, p := range peers {
		if !slices.Contains(p.Tags, t.cfg.Tag) {
			t.mu.Lock()
			if _, known := t.nodes[p.ID]; known {
				// Still on the tailnet but no longer tagged: drop at once.
				t.log.Info("node lost tag, dropping it", "host", p.HostName)
				delete(t.nodes, p.ID)
			}
			t.mu.Unlock()
			continue
		}
		if _, ok := PreferredAddr(p.IPs); !ok {
			t.log.Warn("node has no tailnet address", "host", p.HostName)
			continue
		}
		targets = append(targets, p)
	}

	var wg sync.WaitGroup
	sem := make(chan struct{}, t.cfg.Concurrency)
	for _, p := range targets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			addr, _ := PreferredAddr(p.IPs)
			m, err := t.fetcher.Fetch(ctx, addr)
			t.mu.Lock()
			defer t.mu.Unlock()
			if err != nil {
				if _, already := t.failing[p.ID]; already {
					t.log.Debug("fetching manifest still failing", "host", p.HostName, "addr", addr, "err", err)
				} else {
					t.failing[p.ID] = struct{}{}
					t.log.Warn("fetching manifest failed", "host", p.HostName, "addr", addr, "err", err)
				}
				return
			}
			if _, was := t.failing[p.ID]; was {
				delete(t.failing, p.ID)
				t.log.Info("fetching manifest recovered", "host", p.HostName, "addr", addr)
			}
			t.nodes[p.ID] = &Node{
				ID:       p.ID,
				HostName: p.HostName,
				IPs:      slices.Clone(p.IPs),
				Services: m.Services,
				Metrics:  m.Metrics,
				LastOK:   t.cfg.Now(),
			}
		}()
	}
	wg.Wait()

	t.mu.Lock()
	defer t.mu.Unlock()

	// Forget failures of nodes that are no longer queried, so a node that
	// comes back later is logged afresh.
	for id := range t.failing {
		if !slices.ContainsFunc(targets, func(p Peer) bool { return p.ID == id }) {
			delete(t.failing, id)
		}
	}

	t.expire()
	return nil
}

// expire drops nodes whose last good manifest is older than the grace
// period. Must be called with t.mu held.
func (t *Tracker) expire() {
	now := t.cfg.Now()
	for id, n := range t.nodes {
		if now.Sub(n.LastOK) > t.cfg.Grace {
			t.log.Info("node expired, dropping it", "host", n.HostName, "lastOK", n.LastOK)
			delete(t.nodes, id)
		}
	}
}

// Nodes returns the known nodes sorted by host name, then node ID, so
// consumers resolving conflicts between nodes do so deterministically. The
// returned nodes must not be modified.
func (t *Tracker) Nodes() []Node {
	t.mu.Lock()
	defer t.mu.Unlock()
	ids := slices.SortedFunc(maps.Keys(t.nodes), func(a, b string) int {
		return cmp.Or(cmp.Compare(t.nodes[a].HostName, t.nodes[b].HostName), cmp.Compare(a, b))
	})
	nodes := make([]Node, 0, len(ids))
	for _, id := range ids {
		nodes = append(nodes, *t.nodes[id])
	}
	return nodes
}

// SaveState writes the known nodes to the state file, if one is configured
// and they changed.
func (t *Tracker) SaveState() error {
	if t.cfg.StatePath == "" {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	b, err := json.MarshalIndent(t.nodes, "", "  ")
	if err != nil {
		return err
	}
	if slices.Equal(b, t.lastState) {
		return nil
	}
	if err := atomicfile.Write(t.cfg.StatePath, b, 0o644); err != nil {
		return fmt.Errorf("writing state file: %w", err)
	}
	t.lastState = b
	return nil
}

// PreferredAddr picks the address used to reach a node, preferring IPv4.
func PreferredAddr(ips []netip.Addr) (netip.Addr, bool) {
	for _, ip := range ips {
		if ip.Is4() {
			return ip, true
		}
	}
	if len(ips) > 0 {
		return ips[0], true
	}
	return netip.Addr{}, false
}
