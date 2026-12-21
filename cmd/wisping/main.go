// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

// Command wisping is a latency and packet-loss monitor inspired by SmokePing.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/neverprepared/wisping/internal/config"
)

// version is overridden at build time with -ldflags "-X main.version=...".
var version = "dev"

const usage = `usage: wisping <command> [flags]

commands:
  serve          probe the configured targets and store the results
                 --config <file> --data <dir> [--log-level info]
  check-config   validate a config file
                 --config <file>
  version        print the version`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	switch args[0] {
	case "version":
		fmt.Fprintln(stdout, "wisping", version)
		return 0
	case "serve":
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		// Once the first signal has started the shutdown, give the signals
		// back their default action, so a second one ends a shutdown that
		// has hung.
		go func() {
			<-ctx.Done()
			stop()
		}()
		return serve(ctx, args[1:], stderr)
	case "check-config":
		return checkConfig(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "unknown command %q\n%s\n", args[0], usage)
		return 2
	}
}

func checkConfig(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("check-config", flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := fs.String("config", "", "path to the config file")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *path == "" {
		fmt.Fprintln(stderr, "check-config: --config is required")
		return 2
	}
	snap, err := config.Load(*path)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	noun := "targets"
	if len(snap.Targets) == 1 {
		noun = "target"
	}
	fmt.Fprintf(stdout, "config ok: %d %s\n", len(snap.Targets), noun)
	return 0
}
