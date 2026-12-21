// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

// Command wisping is a latency and packet-loss monitor inspired by SmokePing.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/neverprepared/wisping/internal/config"
)

// version is overridden at build time with -ldflags "-X main.version=...".
var version = "dev"

const usage = `usage: wisping <command> [flags]

commands:
  version        print the version
  check-config   validate a config file`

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
