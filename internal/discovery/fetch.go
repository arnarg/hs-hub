package discovery

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"time"
)

// maxManifestSize caps how much of a manifest response is read.
const maxManifestSize = 1 << 20

// Manifest is the document each node serves, e.g.
//
//	{
//	  "services": ["reader.example.com", "db.example.com"],
//	  "metrics": [{"job": "node", "port": 9100}]
//	}
//
// Each consumer uses only its own part: hs-hub the services, hs-prom-sd the
// metrics. Unknown fields are ignored, so the manifest can grow without
// breaking older consumers.
type Manifest struct {
	// Services are DNS names served by the node.
	Services []string `json:"services"`
	// Metrics are Prometheus metrics endpoints on the node.
	Metrics []MetricsEndpoint `json:"metrics,omitempty"`
}

// MetricsEndpoint is a Prometheus metrics endpoint on the node announcing
// it. It is validated by the consumer, not when decoding, so an invalid
// entry only drops that entry.
type MetricsEndpoint struct {
	// Job is the Prometheus job label.
	Job string `json:"job"`
	// Port is the TCP port the endpoint listens on, on the node's tailnet
	// address.
	Port int `json:"port"`
	// Path is the HTTP path of the endpoint, "/metrics" if empty.
	Path string `json:"path,omitempty"`
}

// HTTPFetcher fetches manifests over plain HTTP. Transport security comes
// from the tailnet itself.
type HTTPFetcher struct {
	Port    uint16
	Path    string
	Timeout time.Duration
	Client  *http.Client
}

func (f *HTTPFetcher) Fetch(ctx context.Context, addr netip.Addr) (Manifest, error) {
	if f.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, f.Timeout)
		defer cancel()
	}

	url := fmt.Sprintf("http://%s%s", netip.AddrPortFrom(addr, f.Port), f.Path)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return Manifest{}, err
	}
	req.Header.Set("Accept", "application/json")

	client := f.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return Manifest{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return Manifest{}, fmt.Errorf("unexpected status %s", resp.Status)
	}

	var m Manifest
	dec := json.NewDecoder(io.LimitReader(resp.Body, maxManifestSize))
	if err := dec.Decode(&m); err != nil {
		return Manifest{}, fmt.Errorf("decoding manifest: %w", err)
	}
	if m.Services == nil {
		m.Services = []string{}
	}
	return m, nil
}
