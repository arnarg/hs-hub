// Command hs-prom-sd writes the Prometheus metrics endpoints announced by
// tailnet nodes to a Prometheus file_sd targets file.
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/arnarg/hs-hub/internal/cli"
	"github.com/arnarg/hs-hub/internal/promsd"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "hs-prom-sd:", err)
		os.Exit(1)
	}
}

func run() error {
	d := cli.RegisterDiscovery(flag.CommandLine, "targets")
	output := flag.String("output", "", "file_sd targets file read by Prometheus")
	flag.Parse()

	log, err := d.Logger()
	if err != nil {
		return err
	}
	if *output == "" {
		return fmt.Errorf("-output is required")
	}

	tracker, err := d.Tracker(log)
	if err != nil {
		return err
	}
	sd, err := promsd.New(promsd.Config{OutputPath: *output}, tracker, log)
	if err != nil {
		return err
	}

	if !d.Once {
		log.Info("starting", "tag", d.Tag, "interval", d.Interval, "output", *output)
	}
	return d.Loop(log, sd.Round, nil, nil)
}
