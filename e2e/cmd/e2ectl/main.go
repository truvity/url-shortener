// Command e2ectl is the integration suite's install half, as explicit steps a
// workflow or a person runs one by one (so the uninstall is its own
// `if: always()` step, which holds even when the job is cancelled, where a
// shell trap does not). Every verb works on ONE lane: ci-<run id> in CI,
// emp-<slug> for a person (see package devel).
//
//	e2ectl sweep       remove the CI lanes of earlier runs that were killed
//	e2ectl install     install (or upgrade) the lane; a sleeping lane is woken first
//	e2ectl wait        wait until the lane's public host answers
//	e2ectl check       fail clearly unless the lane has a working install
//	e2ectl env         print the variables the test process reads
//	e2ectl url         print the lane's public base URL
//	e2ectl status      lane, namespace, releases, readiness, age (read only)
//	e2ectl logs [-f] [component]
//	e2ectl sleep       scale the lane to zero and hibernate its database
//	e2ectl wake        undo sleep
//	e2ectl reset       clear the lane's data, keep its infrastructure
//	e2ectl uninstall   remove the lane's three releases
//
// It reaches the cluster through the Kubernetes API only (see package devel),
// and takes everything about the estate from the environment.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"sort"
	"syscall"
	"time"

	"github.com/truvity/url-shortener/e2e/devel"
)

const usage = "usage: e2ectl sweep|install|wait|check|env|url|status|logs [-f] [component]|sleep|wake|reset|uninstall"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "e2ectl:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New(usage)
	}

	verb, rest := args[0], args[1:]

	if verb != "logs" && len(rest) != 0 {
		return errors.New(usage)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Only an install, a wait, the suite's environment, a URL and a reset
	// need the estate's particulars; the rest touch the lane's own objects.
	var (
		cfg devel.Config
		err error
	)

	switch verb {
	case "install", "wait", "env", "url", "reset":
		cfg, err = devel.FromEnv(ctx)
	case "sweep", "check", "status", "logs", "sleep", "wake", "uninstall":
		cfg, err = devel.FromEnvLane(ctx)
	default:
		return fmt.Errorf("unknown verb %q: %s", verb, usage)
	}

	if err != nil {
		return err
	}

	switch verb {
	case "sweep":
		return devel.Sweep(ctx, cfg, 3*time.Hour)
	case "install":
		return devel.Install(ctx, cfg)
	case "wait":
		return devel.WaitPublic(ctx, cfg.BaseURL(), devel.NewTokenSource(cfg.Issuer))
	case "check":
		return devel.Require(ctx, cfg)
	case "url":
		fmt.Println(cfg.BaseURL())

		return nil
	case "status":
		return devel.Status(ctx, cfg, os.Stdout)
	case "logs":
		return logs(ctx, cfg, rest)
	case "sleep":
		return devel.Sleep(ctx, cfg)
	case "wake":
		return devel.Wake(ctx, cfg)
	case "reset":
		return devel.Reset(ctx, cfg)
	case "uninstall":
		// Not the signal-cancelled context: a cancelled job must still
		// clean up.
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Minute)
		defer cancel()

		return devel.Uninstall(cleanup, cfg)
	default: // env
		env := devel.Env(cfg)

		keys := make([]string, 0, len(env))
		for k := range env {
			keys = append(keys, k)
		}

		sort.Strings(keys)

		for _, k := range keys {
			fmt.Printf("%s=%s\n", k, env[k])
		}

		return nil
	}
}

func logs(ctx context.Context, cfg devel.Config, args []string) error {
	var (
		follow    bool
		component string
	)

	for _, a := range args {
		switch {
		case a == "-f" || a == "--follow":
			follow = true
		case component == "":
			component = a
		default:
			return errors.New("usage: e2ectl logs [-f] [component]")
		}
	}

	return devel.Logs(ctx, cfg, component, follow)
}
