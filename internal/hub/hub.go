// Package hub renders the services announced by tailnet nodes into a
// Headscale extra records file.
//
// Each round the hub updates the discovery tracker and writes A/AAAA records
// pointing each name a node announces at the tailnet IPs of the node that
// claimed it, merged with the records of an optional static records file.
package hub

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/arnarg/hs-hub/internal/atomicfile"
	"github.com/arnarg/hs-hub/internal/discovery"
)

// Record is a single entry in Headscale's extra records file. It mirrors
// tailcfg.DNSRecord.
type Record struct {
	Name  string `json:"name"`
	Type  string `json:"type"`
	Value string `json:"value"`
}

// Config controls which names are accepted and where records are written.
type Config struct {
	// Domains that published names must be strictly below.
	Domains []string
	// ExcludeDomains are rejected even when below an allowed domain, e.g. the
	// MagicDNS base domain so nodes cannot shadow MagicDNS names.
	ExcludeDomains []string
	// Reserved names are never published, e.g. names with public DNS records
	// such as the Headscale server itself.
	Reserved []string
	// OutputPath is the records file Headscale reads (dns.extra_records_path).
	OutputPath string
	// StaticRecordsPath optionally names a records file, in the same format
	// as the output, whose records are merged into the output, e.g. one
	// managed by Headplane. Its names take precedence over node claims.
	StaticRecordsPath string

	reserved map[string]struct{}
}

// Hub writes the records file from the nodes known to a tracker.
type Hub struct {
	cfg     Config
	tracker *discovery.Tracker
	log     *slog.Logger

	mu sync.Mutex
	// staticRaw is the last content read from the static records file and
	// static the records of the last content that parsed.
	staticRaw     []byte
	staticLoaded  bool
	static        []Record
	staticReadErr bool
}

// New creates a hub writing the records of the nodes known to tracker.
func New(cfg Config, tracker *discovery.Tracker, log *slog.Logger) (*Hub, error) {
	if len(cfg.Domains) == 0 {
		return nil, errors.New("at least one domain must be set")
	}
	if cfg.OutputPath == "" {
		return nil, errors.New("output path must be set")
	}
	for i, d := range cfg.Domains {
		cfg.Domains[i] = normalizeName(d)
	}
	for i, d := range cfg.ExcludeDomains {
		cfg.ExcludeDomains[i] = normalizeName(d)
	}
	cfg.reserved = make(map[string]struct{}, len(cfg.Reserved))
	for _, r := range cfg.Reserved {
		cfg.reserved[normalizeName(r)] = struct{}{}
	}

	return &Hub{cfg: cfg, tracker: tracker, log: log}, nil
}

// Round updates the tracker and rewrites the records file if the result
// changed.
func (h *Hub) Round(ctx context.Context) error {
	if err := h.tracker.Update(ctx); err != nil {
		return err
	}

	h.mu.Lock()
	h.loadStatic()
	err := h.writeRecords(h.build(h.tracker.Nodes()))
	h.mu.Unlock()
	if err != nil {
		return err
	}
	return h.tracker.SaveState()
}

// RefreshStatic rereads the static records file and, if its records changed,
// rewrites the records file from the known nodes without fetching manifests.
func (h *Hub) RefreshStatic() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.loadStatic() {
		return nil
	}
	return h.writeRecords(h.build(h.tracker.Nodes()))
}

// loadStatic rereads the static records file and reports whether its records
// changed. A missing file holds no records. A file that cannot be read or
// parsed keeps the last good records, since another program may be in the
// middle of writing it. Must be called with h.mu held.
func (h *Hub) loadStatic() bool {
	path := h.cfg.StaticRecordsPath
	if path == "" {
		return false
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		b, err = nil, nil
	}
	if err != nil {
		if !h.staticReadErr {
			h.staticReadErr = true
			h.log.Warn("reading static records failed, keeping last good records", "path", path, "err", err)
		}
		return false
	}
	if h.staticReadErr {
		h.staticReadErr = false
		h.log.Info("reading static records recovered", "path", path)
	}
	if h.staticLoaded && bytes.Equal(b, h.staticRaw) {
		return false
	}
	h.staticRaw, h.staticLoaded = b, true

	recs, err := h.parseStatic(b)
	if err != nil {
		h.log.Warn("ignoring unparsable static records, keeping last good records", "path", path, "err", err)
		return false
	}
	if slices.Equal(recs, h.static) {
		return false
	}
	h.static = recs
	h.log.Info("loaded static records", "path", path, "records", len(recs))
	return true
}

// parseStatic decodes a records file, skipping invalid records. Empty
// content holds no records.
func (h *Hub) parseStatic(b []byte) ([]Record, error) {
	if len(bytes.TrimSpace(b)) == 0 {
		return []Record{}, nil
	}
	var raw []Record
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, err
	}
	recs := []Record{}
	for _, r := range raw {
		name := normalizeName(r.Name)
		typ := strings.ToUpper(strings.TrimSpace(r.Type))
		reject := func(reason string) {
			h.log.Warn("rejecting static record", "name", r.Name, "type", r.Type, "value", r.Value, "reason", reason)
		}
		if !validHostname(name) {
			reject("invalid hostname")
			continue
		}
		ip, err := netip.ParseAddr(strings.TrimSpace(r.Value))
		switch {
		case typ != "A" && typ != "AAAA":
			reject("unsupported type")
			continue
		case err != nil || ip.Zone() != "":
			reject("invalid address")
			continue
		case typ == "A" && !ip.Unmap().Is4(), typ == "AAAA" && !ip.Is6():
			reject("address does not match type")
			continue
		}
		if typ == "A" {
			ip = ip.Unmap()
		}
		rec := Record{Name: name, Type: typ, Value: ip.String()}
		if !slices.Contains(recs, rec) {
			recs = append(recs, rec)
		}
	}
	slices.SortFunc(recs, compareRecords)
	return recs, nil
}

// staticOwner is the owner logged for names taken by static records.
const staticOwner = "static records"

// build renders the static records and the records for nodes. Static
// records take precedence; conflicting node claims go to the node that
// comes first, and nodes are sorted by host name (then node ID), so the
// result is deterministic. Must be called with h.mu held.
func (h *Hub) build(nodes []discovery.Node) []Record {
	owner := map[string]string{}
	recs := slices.Clone(h.static)
	if recs == nil {
		recs = []Record{}
	}
	for _, r := range h.static {
		owner[r.Name] = staticOwner
	}
	for _, n := range nodes {
		for _, raw := range n.Services {
			name := normalizeName(raw)
			if reason := h.cfg.checkName(name); reason != "" {
				h.log.Warn("rejecting name", "host", n.HostName, "name", raw, "reason", reason)
				continue
			}
			if o, taken := owner[name]; taken {
				if o != n.HostName {
					h.log.Warn("name conflict", "name", name, "owner", o, "rejected", n.HostName)
				}
				continue
			}
			owner[name] = n.HostName
			for _, ip := range n.IPs {
				typ := "A"
				if ip.Is6() {
					typ = "AAAA"
				}
				recs = append(recs, Record{Name: name, Type: typ, Value: ip.String()})
			}
		}
	}

	slices.SortFunc(recs, compareRecords)
	return recs
}

func compareRecords(a, b Record) int {
	return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Type, b.Type), cmp.Compare(a.Value, b.Value))
}

func (h *Hub) writeRecords(recs []Record) error {
	b, err := json.MarshalIndent(recs, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	wrote, err := atomicfile.WriteIfChanged(h.cfg.OutputPath, b, 0o644)
	if err != nil {
		return fmt.Errorf("writing records file: %w", err)
	}
	if wrote {
		h.log.Info("wrote records file", "path", h.cfg.OutputPath, "records", len(recs))
	}
	return nil
}
