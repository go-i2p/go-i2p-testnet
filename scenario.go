package main

// Phase 3: scripted scenario runner. A scenario file is a plain-text list of
// the same commands the interactive CLI accepts (start, add, sync, stop,
// sleep, ...), one per line, so a repeatable experiment — "start 3 i2pd + 1
// go-i2p, sync, pause router-2 for 60 s, resume, stop" — can be run
// non-interactively with `go-i2p-testnet -script <file>` or the `run <file>`
// CLI command.
//
// Timing is reported honestly: every step logs its wall-clock duration and a
// failing step aborts the run (no silent retries), per the roadmap's
// scenario-flakiness risk note.

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/docker/docker/client"
)

// scenarioStep is one parsed line of a scenario file.
type scenarioStep struct {
	Line int      // 1-based line number in the file, for error messages
	Cmd  string   // command name (start, add, sync, sleep, ...)
	Args []string // remaining tokens
}

// parseScenarioFile reads a scenario script. Blank lines and # comments are
// skipped; every other non-empty line must start with a known command.
func parseScenarioFile(path string) ([]scenarioStep, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var steps []scenarioStep
	sc := bufio.NewScanner(f)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.Fields(line)
		steps = append(steps, scenarioStep{Line: lineNo, Cmd: parts[0], Args: parts[1:]})
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return steps, nil
}

// scenarioCommands is the set of commands a scenario file may use. It mirrors
// the interactive command loop minus the interactive-only ones (logs streams
// forever; dashboard is started automatically with `start`).
var scenarioCommands = map[string]bool{
	"start":         true,
	"stop":          true,
	"add":           true,
	"sync":          true,
	"sync_shared":   true,
	"sync_netdb":    true,
	"verify_netdb":  true,
	"peers":         true,
	"status":        true,
	"usage":         true,
	"sleep":         true,
	"pause":         true,
	"resume":        true,
	"restart":       true,
	"echo":          true,
	"require_peers": true,
}

// runScenario executes a scenario file against the CLI. It returns an error
// on the first failing step; the caller decides whether to clean up.
func runScenario(cli *client.Client, ctx context.Context, path string) error {
	steps, err := parseScenarioFile(path)
	if err != nil {
		return err
	}
	if len(steps) == 0 {
		return fmt.Errorf("scenario file %s contains no steps", path)
	}
	fmt.Printf("Running scenario %s (%d steps)\n", path, len(steps))
	for i, st := range steps {
		if !scenarioCommands[st.Cmd] {
			return fmt.Errorf("line %d: unknown scenario command %q (allowed: %s)",
				st.Line, st.Cmd, sortedScenarioCommands())
		}
		start := time.Now()
		fmt.Printf("[%s] step %d/%d (line %d): %s\n",
			start.Format("15:04:05"), i+1, len(steps), st.Line, strings.Join(append([]string{st.Cmd}, st.Args...), " "))
		if err := runScenarioStep(cli, ctx, st); err != nil {
			return fmt.Errorf("line %d (%s): %w", st.Line, st.Cmd, err)
		}
		fmt.Printf("[%s] step %d/%d done in %s\n",
			time.Now().Format("15:04:05"), i+1, len(steps), time.Since(start).Round(time.Millisecond))
	}
	fmt.Printf("Scenario %s completed (%d steps)\n", path, len(steps))
	return nil
}

// sortedScenarioCommands lists the allowed commands for error messages.
func sortedScenarioCommands() string {
	names := make([]string, 0, len(scenarioCommands))
	for name := range scenarioCommands {
		names = append(names, name)
	}
	// Simple insertion sort keeps this dependency-free and the list tiny.
	for i := 1; i < len(names); i++ {
		for j := i; j > 0 && names[j] < names[j-1]; j-- {
			names[j], names[j-1] = names[j-1], names[j]
		}
	}
	return strings.Join(names, ", ")
}

// runScenarioStep executes one scenario step. Steps that map 1:1 onto the
// interactive commands delegate to the same functions; the scenario-only
// commands (sleep, pause, resume, restart, echo, require_peers) act on the
// tracked router list.
func runScenarioStep(cli *client.Client, ctx context.Context, st scenarioStep) error {
	switch st.Cmd {
	case "start":
		if running {
			return fmt.Errorf("testnet is already running")
		}
		if err := start(cli, ctx); err != nil {
			return fmt.Errorf("start failed: %w", err)
		}
		if !dashDisabled {
			if err := startDashboard(cli, ctx, false); err != nil {
				return fmt.Errorf("dashboard failed to start: %w", err)
			}
		}
		return nil
	case "stop":
		if !running {
			return fmt.Errorf("testnet is not running")
		}
		stopScenarioTestnet(cli, ctx)
		return nil
	case "add":
		if !running {
			return fmt.Errorf("testnet is not running")
		}
		if len(st.Args) < 1 {
			return fmt.Errorf("add needs a router type (goi2p_router|i2pd_router|i2pjava_router)")
		}
		mode, modeErr := resolveFloodfillMode(append([]string{"add"}, st.Args...))
		if modeErr != nil {
			return modeErr
		}
		switch st.Args[0] {
		case "goi2p_router":
			return addGOI2PRouter(cli, ctx, mode)
		case "i2pd_router":
			return addI2PDRouter(cli, ctx, mode)
		case "i2pjava_router":
			return addI2PJavaRouter(cli, ctx, mode)
		default:
			return fmt.Errorf("unknown router type %q", st.Args[0])
		}
	case "sync":
		if !running {
			return fmt.Errorf("testnet is not running")
		}
		syncShared(cli, ctx)
		syncNetDb(cli, ctx)
		return nil
	case "sync_shared":
		if !running {
			return fmt.Errorf("testnet is not running")
		}
		syncShared(cli, ctx)
		return nil
	case "sync_netdb":
		if !running {
			return fmt.Errorf("testnet is not running")
		}
		syncNetDb(cli, ctx)
		return nil
	case "verify_netdb":
		if !running {
			return fmt.Errorf("testnet is not running")
		}
		verifyNetDb(cli, ctx)
		return nil
	case "peers":
		if !running {
			return fmt.Errorf("testnet is not running")
		}
		showPeers(cli, ctx)
		return nil
	case "status":
		status(cli, ctx)
		return nil
	case "usage":
		if !running {
			return fmt.Errorf("testnet is not running")
		}
		usage(cli, ctx)
		return nil
	case "sleep":
		if len(st.Args) != 1 {
			return fmt.Errorf("sleep takes one duration (e.g. 60s, 1m, 90)")
		}
		d, err := parseScenarioDuration(st.Args[0])
		if err != nil {
			return err
		}
		select {
		case <-time.After(d):
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	case "pause":
		name, err := scenarioRouterName(st)
		if err != nil {
			return err
		}
		return pauseRouter(cli, ctx, name)
	case "resume":
		name, err := scenarioRouterName(st)
		if err != nil {
			return err
		}
		return resumeRouter(cli, ctx, name)
	case "restart":
		name, err := scenarioRouterName(st)
		if err != nil {
			return err
		}
		return restartRouter(cli, ctx, name)
	case "echo":
		fmt.Println(strings.Join(st.Args, " "))
		return nil
	case "require_peers":
		// require_peers <n>: fail unless every running router reports at
		// least n active peers — the honest way to gate a scenario on
		// bootstrap progress instead of sleeping and hoping.
		if len(st.Args) != 1 {
			return fmt.Errorf("require_peers takes one integer")
		}
		want, err := strconv.Atoi(st.Args[0])
		if err != nil {
			return fmt.Errorf("require_peers: %w", err)
		}
		return requirePeers(cli, ctx, want)
	}
	return fmt.Errorf("unhandled command %q", st.Cmd)
}

// scenarioRouterName resolves the router argument of pause/resume/restart.
// The argument is either a container name (router-i2pd-2) or a bare router
// ID (2), which is expanded to the tracked router's name.
func scenarioRouterName(st scenarioStep) (string, error) {
	if len(st.Args) != 1 {
		return "", fmt.Errorf("%s takes one router name or ID", st.Cmd)
	}
	arg := st.Args[0]
	mu.Lock()
	defer mu.Unlock()
	for _, r := range routers {
		if r.Name == arg || strconv.Itoa(r.ID) == arg {
			return r.Name, nil
		}
	}
	return "", fmt.Errorf("no such router %q", arg)
}

// stopScenarioTestnet mirrors the interactive "stop" command.
func stopScenarioTestnet(cli *client.Client, ctx context.Context) {
	stopDashboard()
	logMgr.StopAll()
	cleanup(cli, ctx, createdContainers, createdVolumes, NETWORK)
	running = false
	mu.Lock()
	routers = nil
	createdContainers = nil
	createdVolumes = nil
	sharedVolumeName = ""
	mu.Unlock()
}

// parseScenarioDuration accepts a Go duration ("60s", "1m30s") or a bare
// number of seconds ("90").
func parseScenarioDuration(v string) (time.Duration, error) {
	if d, err := time.ParseDuration(v); err == nil {
		if d < 0 {
			return 0, fmt.Errorf("negative duration %q", v)
		}
		return d, nil
	}
	if secs, err := strconv.Atoi(v); err == nil {
		if secs < 0 {
			return 0, fmt.Errorf("negative duration %q", v)
		}
		return time.Duration(secs) * time.Second, nil
	}
	return 0, fmt.Errorf("bad duration %q", v)
}
