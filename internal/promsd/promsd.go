// Package promsd renders the metrics endpoints announced by tailnet nodes
// into a Prometheus file_sd targets file.
//
// Each round it updates the discovery tracker and writes one target group
// per endpoint, addressed at the announcing node's tailnet IP. The address
// comes from tailscaled, never from the manifest, so a node can only point
// Prometheus at ports on itself.
package promsd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"sync"

	"github.com/arnarg/hs-hub/internal/atomicfile"
	"github.com/arnarg/hs-hub/internal/discovery"
)

// DefaultPath is the metrics path of endpoints that don't set one.
const DefaultPath = "/metrics"

// Labels Prometheus reads from a target group.
const (
	labelJob         = "job"
	labelInstance    = "instance"
	labelMetricsPath = "__metrics_path__"
)

// TargetGroup is an entry in a Prometheus file_sd file.
type TargetGroup struct {
	Targets []string          `json:"targets"`
	Labels  map[string]string `json:"labels"`
}

// Config controls where targets are written.
type Config struct {
	// OutputPath is the file_sd file Prometheus reads.
	OutputPath string
}

// SD writes the targets file from the nodes known to a tracker.
type SD struct {
	cfg     Config
	tracker *discovery.Tracker
	log     *slog.Logger

	mu sync.Mutex
	// rejected holds the endpoints rejected in the last round, so each
	// rejection is only logged when it first appears.
	rejected map[string]struct{}
}

// New creates an SD writing the targets of the nodes known to tracker.
func New(cfg Config, tracker *discovery.Tracker, log *slog.Logger) (*SD, error) {
	if cfg.OutputPath == "" {
		return nil, errors.New("output path must be set")
	}
	return &SD{cfg: cfg, tracker: tracker, log: log, rejected: map[string]struct{}{}}, nil
}

// Round updates the tracker and rewrites the targets file if the result
// changed.
func (s *SD) Round(ctx context.Context) error {
	if err := s.tracker.Update(ctx); err != nil {
		return err
	}

	s.mu.Lock()
	err := s.write(s.build(s.tracker.Nodes()))
	s.mu.Unlock()
	if err != nil {
		return err
	}
	return s.tracker.SaveState()
}

// build renders a target group for every valid endpoint of nodes. Must be
// called with s.mu held.
func (s *SD) build(nodes []discovery.Node) []TargetGroup {
	groups := []TargetGroup{}
	rejected := map[string]struct{}{}
	for _, n := range nodes {
		addr, ok := discovery.PreferredAddr(n.IPs)
		if !ok {
			continue
		}
		jobs := map[string]struct{}{}
		for _, ep := range n.Metrics {
			path := ep.Path
			if path == "" {
				path = DefaultPath
			}
			reason := checkEndpoint(ep.Job, ep.Port, path)
			if _, dup := jobs[ep.Job]; reason == "" && dup {
				// The second one would get the same job and instance labels.
				reason = "duplicate job"
			}
			if reason != "" {
				key := fmt.Sprintf("%s\x00%s\x00%d\x00%s\x00%s", n.ID, ep.Job, ep.Port, path, reason)
				rejected[key] = struct{}{}
				if _, seen := s.rejected[key]; !seen {
					s.log.Warn("rejecting metrics endpoint", "host", n.HostName, "job", ep.Job, "port", ep.Port, "path", ep.Path, "reason", reason)
				}
				continue
			}
			jobs[ep.Job] = struct{}{}
			groups = append(groups, TargetGroup{
				Targets: []string{netip.AddrPortFrom(addr, uint16(ep.Port)).String()},
				Labels: map[string]string{
					labelJob:         ep.Job,
					labelInstance:    n.HostName,
					labelMetricsPath: path,
				},
			})
		}
	}
	s.rejected = rejected

	slices.SortFunc(groups, func(a, b TargetGroup) int {
		return cmp.Or(
			cmp.Compare(a.Labels[labelJob], b.Labels[labelJob]),
			cmp.Compare(a.Labels[labelInstance], b.Labels[labelInstance]),
			slices.Compare(a.Targets, b.Targets),
		)
	})
	return groups
}

// checkEndpoint returns an empty string if an endpoint may be published,
// otherwise a short reason why it was rejected.
func checkEndpoint(job string, port int, path string) string {
	if !validJob(job) {
		return "invalid job"
	}
	if port < 1 || port > 65535 {
		return "invalid port"
	}
	if !validPath(path) {
		return "invalid path"
	}
	return ""
}

// validJob reports whether job is a reasonable job label: 1-64 ASCII
// letters, digits, '_', '-' or '.', starting with a letter or '_'.
func validJob(job string) bool {
	if job == "" || len(job) > 64 {
		return false
	}
	for i := 0; i < len(job); i++ {
		c := job[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c == '_':
		case (c >= '0' && c <= '9' || c == '-' || c == '.') && i > 0:
		default:
			return false
		}
	}
	return true
}

// validPath reports whether path is an absolute URL path without a query,
// fragment, spaces or control characters. Prometheus takes query
// parameters from the scrape config, not the path.
func validPath(path string) bool {
	if !strings.HasPrefix(path, "/") || len(path) > 256 {
		return false
	}
	for _, c := range []byte(path) {
		if c <= ' ' || c == 0x7f || c == '?' || c == '#' {
			return false
		}
	}
	return true
}

func (s *SD) write(groups []TargetGroup) error {
	b, err := json.MarshalIndent(groups, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	wrote, err := atomicfile.WriteIfChanged(s.cfg.OutputPath, b, 0o644)
	if err != nil {
		return fmt.Errorf("writing targets file: %w", err)
	}
	if wrote {
		jobs := map[string]struct{}{}
		for _, g := range groups {
			jobs[g.Labels[labelJob]] = struct{}{}
		}
		s.log.Info("wrote targets file", "path", s.cfg.OutputPath, "targets", len(groups), "jobs", strings.Join(slices.Sorted(maps.Keys(jobs)), ","))
	}
	return nil
}
