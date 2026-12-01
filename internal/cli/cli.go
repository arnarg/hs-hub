// Package cli holds the flags and main loop shared by hs-hub and
// hs-prom-sd.
package cli

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/arnarg/hs-hub/internal/discovery"
	"github.com/arnarg/hs-hub/internal/localapi"
)

// Discovery holds the flags controlling manifest discovery.
type Discovery struct {
	Socket       string
	Tag          string
	Port         uint
	Path         string
	State        string
	Interval     time.Duration
	FetchTimeout time.Duration
	Grace        time.Duration
	Concurrency  int
	Once         bool
	LogLevel     string
}

// RegisterDiscovery registers the discovery flags on fs. keep describes
// what a node's last good manifest provides, for the -grace help text.
func RegisterDiscovery(fs *flag.FlagSet, keep string) *Discovery {
	d := &Discovery{}
	fs.StringVar(&d.Socket, "socket", localapi.DefaultSocket, "tailscaled LocalAPI socket")
	fs.StringVar(&d.Tag, "tag", "tag:server", "tag nodes must carry for their manifest to be fetched")
	fs.UintVar(&d.Port, "manifest-port", 7777, "port nodes serve their manifest on")
	fs.StringVar(&d.Path, "manifest-path", "/services.json", "HTTP path of the manifest")
	fs.StringVar(&d.State, "state", "", "optional file persisting known nodes across restarts")
	fs.DurationVar(&d.Interval, "interval", 30*time.Second, "time between rounds")
	fs.DurationVar(&d.FetchTimeout, "fetch-timeout", 3*time.Second, "timeout for a single manifest fetch")
	fs.DurationVar(&d.Grace, "grace", 10*time.Minute, "how long to keep "+keep+" of unreachable nodes")
	fs.IntVar(&d.Concurrency, "concurrency", 16, "maximum parallel manifest fetches")
	fs.BoolVar(&d.Once, "once", false, "run a single round and exit")
	fs.StringVar(&d.LogLevel, "log-level", "info", "log level: debug, info, warn, error")
	return d
}

// Logger returns a logger at the configured level.
func (d *Discovery) Logger() (*slog.Logger, error) {
	var level slog.Level
	if err := level.UnmarshalText([]byte(d.LogLevel)); err != nil {
		return nil, fmt.Errorf("invalid -log-level: %w", err)
	}
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level})), nil
}

// Tracker validates the flags and creates a tracker from them.
func (d *Discovery) Tracker(log *slog.Logger) (*discovery.Tracker, error) {
	if d.Port == 0 || d.Port > 65535 {
		return nil, fmt.Errorf("invalid -manifest-port %d", d.Port)
	}
	if d.Interval <= 0 {
		return nil, fmt.Errorf("-interval must be positive")
	}
	return discovery.New(discovery.Config{
		Tag:         d.Tag,
		Grace:       d.Grace,
		Concurrency: d.Concurrency,
		StatePath:   d.State,
	}, localapi.New(d.Socket), &discovery.HTTPFetcher{
		Port:    uint16(d.Port),
		Path:    d.Path,
		Timeout: d.FetchTimeout,
		Client:  &http.Client{Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}},
	}, log)
}

// Loop runs round every -interval, or once with -once, until SIGINT or
// SIGTERM. SIGHUP triggers a round immediately. Between rounds, onTick runs
// whenever tick fires; a nil tick never fires.
func (d *Discovery) Loop(log *slog.Logger, round func(context.Context) error, tick <-chan time.Time, onTick func()) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if d.Once {
		return round(ctx)
	}

	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	defer signal.Stop(hup)

	ticker := time.NewTicker(d.Interval)
	defer ticker.Stop()

	for {
		if err := round(ctx); err != nil && ctx.Err() == nil {
			log.Error("round failed", "err", err)
		}
		if !wait(ctx, log, ticker.C, hup, tick, onTick) {
			log.Info("shutting down")
			return nil
		}
	}
}

// wait blocks until the next round is due, running onTick whenever tick
// fires. It returns false once ctx is done.
func wait(ctx context.Context, log *slog.Logger, next <-chan time.Time, hup <-chan os.Signal, tick <-chan time.Time, onTick func()) bool {
	for {
		select {
		case <-ctx.Done():
			return false
		case <-next:
			return true
		case <-hup:
			log.Info("SIGHUP received, running round")
			return true
		case <-tick:
			onTick()
		}
	}
}
