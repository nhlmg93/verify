package main

import (
	"flag"
	"fmt"
	"io"
	"time"

	host "github.com/nhlmg93/verify/hosts/go"
	sim "github.com/nhlmg93/verify/hosts/go/gosim"
)

func parseBinTimeout(name string, args []string, stderr io.Writer) (string, time.Duration, error) {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { usage(stderr) }
	bin := flags.String("bin", "", "Gosim test binary")
	timeout := flags.Duration("timeout", 0, "timeout for discovery and each test run (0 uses Gosim's 8s default)")
	if err := flags.Parse(args); err != nil {
		return "", 0, err
	}
	if *bin == "" {
		return "", 0, fmt.Errorf("%s: -bin <path> is required", name)
	}
	if flags.NArg() != 0 {
		return "", 0, fmt.Errorf("%s: unexpected arguments: %v", name, flags.Args())
	}
	if *timeout < 0 {
		return "", 0, fmt.Errorf("%s: -timeout must not be negative", name)
	}
	return *bin, *timeout, nil
}

func loadTests(bin string, timeout time.Duration) ([]host.Test, error) {
	tests, err := sim.Tests(bin, timeout)
	if err != nil {
		return nil, fmt.Errorf("list Gosim tests in %s: %w", bin, err)
	}
	return tests, nil
}

func runServe(args []string, stdout, stderr io.Writer) error {
	bin, timeout, err := parseBinTimeout("serve", args, stderr)
	if err != nil {
		return err
	}
	tests, err := loadTests(bin, timeout)
	if err != nil {
		return err
	}
	if err := host.Serve(tests...); err != nil {
		return fmt.Errorf("serve: %w", err)
	}
	return nil
}

func runList(args []string, stdout, stderr io.Writer) error {
	bin, timeout, err := parseBinTimeout("list", args, stderr)
	if err != nil {
		return err
	}
	tests, err := loadTests(bin, timeout)
	if err != nil {
		return err
	}
	for _, test := range tests {
		if _, err := fmt.Fprintln(stdout, test.ID); err != nil {
			return err
		}
	}
	return nil
}
