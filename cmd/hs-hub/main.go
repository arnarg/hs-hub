// Command hs-hub publishes services announced by tailnet nodes as Headscale
// extra DNS records.
package main

import (
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/arnarg/hs-hub/internal/cli"
	"github.com/arnarg/hs-hub/internal/hub"
)

// listFlag collects a flag that can be repeated and/or comma-separated.
type listFlag []string

func (l *listFlag) String() string { return strings.Join(*l, ",") }

func (l *listFlag) Set(v string) error {
	for s := range strings.SplitSeq(v, ",") {
		if s = strings.TrimSpace(s); s != "" {
			*l = append(*l, s)
		}
	}
	return nil
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "hs-hub:", err)
		os.Exit(1)
	}
}

func run() error {
	var domains, exclude, reserved listFlag

	d := cli.RegisterDiscovery(flag.CommandLine, "names")
	output := flag.String("output", "", "records file read by Headscale (dns.extra_records_path)")
	static := flag.String("static-records", "", "optional records file merged into the output, e.g. one managed by Headplane")
	staticPoll := flag.Duration("static-interval", 2*time.Second, "how often the static records file is checked for changes")
	flag.Var(&domains, "domain", "domain published names must be below (repeatable)")
	flag.Var(&exclude, "exclude-domain", "domain whose names are never published, e.g. the MagicDNS base domain (repeatable)")
	flag.Var(&reserved, "reserved", "name that is never published, e.g. public names (repeatable)")
	flag.Parse()

	log, err := d.Logger()
	if err != nil {
		return err
	}
	if *output == "" {
		return fmt.Errorf("-output is required")
	}
	if len(domains) == 0 {
		return fmt.Errorf("at least one -domain is required")
	}
	if *static != "" && *staticPoll <= 0 {
		return fmt.Errorf("-static-interval must be positive")
	}

	tracker, err := d.Tracker(log)
	if err != nil {
		return err
	}
	h, err := hub.New(hub.Config{
		Domains:           domains,
		ExcludeDomains:    exclude,
		Reserved:          reserved,
		OutputPath:        *output,
		StaticRecordsPath: *static,
	}, tracker, log)
	if err != nil {
		return err
	}

	if !d.Once {
		log.Info("starting", "tag", d.Tag, "domains", domains.String(), "interval", d.Interval, "output", *output)
	}

	// The static records file is polled separately so edits show up quickly
	// without fetching every manifest. A nil channel never fires.
	var staticTick <-chan time.Time
	if *static != "" && !d.Once {
		t := time.NewTicker(*staticPoll)
		defer t.Stop()
		staticTick = t.C
	}

	return d.Loop(log, h.Round, staticTick, func() {
		if err := h.RefreshStatic(); err != nil {
			log.Error("refreshing static records failed", "err", err)
		}
	})
}
