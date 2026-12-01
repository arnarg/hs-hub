// Package discoverytest provides fakes for testing discovery consumers.
package discoverytest

import (
	"context"
	"errors"
	"net/netip"
	"sync"

	"github.com/arnarg/hs-hub/internal/discovery"
)

// Peers is a fixed discovery.PeerSource.
type Peers struct {
	List []discovery.Peer
	Err  error
}

func (f *Peers) Peers(context.Context) ([]discovery.Peer, error) { return f.List, f.Err }

// Fetcher serves manifests by address. A missing address means the fetch
// fails.
type Fetcher struct {
	mu      sync.Mutex
	answers map[netip.Addr]discovery.Manifest
}

func (f *Fetcher) Fetch(_ context.Context, addr netip.Addr) (discovery.Manifest, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, ok := f.answers[addr]
	if !ok {
		return discovery.Manifest{}, errors.New("connection refused")
	}
	return m, nil
}

// Serve makes ip answer with m.
func (f *Fetcher) Serve(ip string, m discovery.Manifest) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.answers == nil {
		f.answers = map[netip.Addr]discovery.Manifest{}
	}
	f.answers[netip.MustParseAddr(ip)] = m
}

// Down makes fetches from ip fail.
func (f *Fetcher) Down(ip string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.answers, netip.MustParseAddr(ip))
}

// Peer builds a peer with an optional IPv4 and IPv6 address.
func Peer(id, host, v4, v6 string, tags ...string) discovery.Peer {
	p := discovery.Peer{ID: id, HostName: host, Tags: tags}
	if v4 != "" {
		p.IPs = append(p.IPs, netip.MustParseAddr(v4))
	}
	if v6 != "" {
		p.IPs = append(p.IPs, netip.MustParseAddr(v6))
	}
	return p
}
