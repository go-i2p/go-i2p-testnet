package main

// Phase 3: the router-lifecycle and connectivity primitives the scenario
// runner needs beyond the interactive command set: pause/resume/restart a
// single router (churn scenarios) and a bootstrap-progress gate
// (require_peers) that fails the run honestly instead of retrying silently.

import (
	"context"
	"fmt"
	"strings"
	"time"

	"go-i2p-testnet/lib/monitor/dashboard"
	"go-i2p-testnet/lib/monitor/i2pcontrol"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/client"
)

// pauseRouter suspends a router's container (docker pause): the process
// freezes but keeps its state, which is the churn primitive the roadmap's
// example scenario asks for ("pause router-2 for 60 s, resume").
func pauseRouter(cli *client.Client, ctx context.Context, name string) error {
	id, err := scenarioContainerID(name)
	if err != nil {
		return err
	}
	if err := cli.ContainerPause(ctx, id); err != nil {
		return fmt.Errorf("pause %s: %w", name, err)
	}
	return nil
}

// resumeRouter unpauses a paused router's container.
func resumeRouter(cli *client.Client, ctx context.Context, name string) error {
	id, err := scenarioContainerID(name)
	if err != nil {
		return err
	}
	if err := cli.ContainerUnpause(ctx, id); err != nil {
		return fmt.Errorf("resume %s: %w", name, err)
	}
	return nil
}

// restartRouter restarts one router container (a harsher churn primitive
// than pause: the router re-bootstraps from its volume).
func restartRouter(cli *client.Client, ctx context.Context, name string) error {
	id, err := scenarioContainerID(name)
	if err != nil {
		return err
	}
	timeout := 10
	if err := cli.ContainerRestart(ctx, id, container.StopOptions{Timeout: &timeout}); err != nil {
		return fmt.Errorf("restart %s: %w", name, err)
	}
	return nil
}

// scenarioContainerID maps a tracked router name to its container ID.
func scenarioContainerID(name string) (string, error) {
	mu.Lock()
	defer mu.Unlock()
	for _, r := range routers {
		if r.Name == name {
			return r.ContainerID, nil
		}
	}
	return "", fmt.Errorf("no such router %q", name)
}

// requirePeers fails the scenario unless every running router reports at
// least want active peers via I2PControl. It polls until the deadline so a
// slow bootstrap is waited for, but it never fabricates success: when the
// deadline passes the run fails with the observed counts printed.
func requirePeers(cli *client.Client, ctx context.Context, want int) error {
	targets := cliRouters()
	if len(targets) == 0 {
		return fmt.Errorf("require_peers: no routers running")
	}
	deadline := time.Now().Add(5 * time.Minute)
	const interval = 10 * time.Second
	for attempt := 1; ; attempt++ {
		missing, err := peersBelow(cli, ctx, targets, want)
		if err != nil {
			return err
		}
		if len(missing) == 0 {
			fmt.Printf("require_peers: all %d routers report >= %d active peers\n", len(targets), want)
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("require_peers: after %v, %d router(s) below %d active peers: %s",
				5*time.Minute, len(missing), want, joinStrings(missing, ", "))
		}
		fmt.Printf("require_peers: attempt %d — %d router(s) below %d active peers (%s); retrying in %s\n",
			attempt, len(missing), want, joinStrings(missing, ", "), interval)
		select {
		case <-time.After(interval):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// peersBelow returns the names of routers whose latest I2PControl sample
// reports fewer than want active peers (or no sample at all).
func peersBelow(cli *client.Client, ctx context.Context, targets []dashboard.Router, want int) ([]string, error) {
	resolver := dashboard.NewResolver(cli)
	src := dashboard.NewSource(func() []dashboard.Router { return targets }, resolver, i2pControlPassword, dashInsecureTLS)
	var missing []string
	for _, t := range src.Targets(ctx) {
		opts := []i2pcontrol.Option{i2pcontrol.WithTimeout(10 * time.Second)}
		switch {
		case t.InsecureTLS:
			opts = append(opts, i2pcontrol.WithInsecureTLS())
		case strings.HasPrefix(t.URL, "https://") && len(t.PinnedCertPEM) > 0:
			opts = append(opts, i2pcontrol.WithPinnedCertPEM(t.PinnedCertPEM))
		}
		c, err := i2pcontrol.New(t.Name, t.URL, t.Password, opts...)
		if err != nil {
			missing = append(missing, t.Name+" (no client)")
			continue
		}
		samp, err := c.Poll(ctx)
		c.Close()
		if err != nil {
			missing = append(missing, t.Name+" (unreachable)")
			continue
		}
		if samp.ActivePeers == nil || int(*samp.ActivePeers) < want {
			missing = append(missing, fmt.Sprintf("%s (%d active)", t.Name, deref64(samp.ActivePeers)))
		}
	}
	return missing, nil
}

func deref64(v *int64) int64 {
	if v == nil {
		return -1
	}
	return *v
}

func joinStrings(parts []string, sep string) string {
	out := ""
	for i, p := range parts {
		if i > 0 {
			out += sep
		}
		out += p
	}
	return out
}
