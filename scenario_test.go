package main

// Phase 3 coverage: the scripted scenario runner. These tests exercise the
// pure logic (file parsing, validation, duration parsing, router-name
// resolution) without Docker; the lifecycle steps themselves are thin
// wrappers over the same functions the interactive CLI uses.

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeScenario(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "scenario.txt")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestParseScenarioFile(t *testing.T) {
	path := writeScenario(t, `# comment line

start
add i2pd_router
sleep 60s   # trailing text is part of the line, not a comment
pause 2
`)
	steps, err := parseScenarioFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) != 4 {
		t.Fatalf("steps = %d, want 4: %+v", len(steps), steps)
	}
	if steps[0].Cmd != "start" || steps[0].Line != 3 {
		t.Errorf("step 0 = %+v", steps[0])
	}
	if steps[1].Cmd != "add" || steps[1].Args[0] != "i2pd_router" {
		t.Errorf("step 1 = %+v", steps[1])
	}
	if steps[2].Cmd != "sleep" || steps[2].Args[0] != "60s" {
		t.Errorf("step 2 = %+v", steps[2])
	}
	if steps[3].Cmd != "pause" || steps[3].Args[0] != "2" {
		t.Errorf("step 3 = %+v", steps[3])
	}
}

func TestParseScenarioFileMissing(t *testing.T) {
	if _, err := parseScenarioFile(filepath.Join(t.TempDir(), "nope.txt")); err == nil {
		t.Fatal("missing file must error")
	}
}

func TestParseScenarioDuration(t *testing.T) {
	if d, err := parseScenarioDuration("90"); err != nil || d != 90*time.Second {
		t.Errorf("90 = %v, %v", d, err)
	}
	if d, err := parseScenarioDuration("1m30s"); err != nil || d != 90*time.Second {
		t.Errorf("1m30s = %v, %v", d, err)
	}
	if _, err := parseScenarioDuration("abc"); err == nil {
		t.Error("abc must error")
	}
	if _, err := parseScenarioDuration("-5"); err == nil {
		t.Error("negative must error")
	}
}

func TestScenarioCommandsCoverPresetSteps(t *testing.T) {
	// Every command used by the shipped presets must be allowed, or the
	// presets fail on their first run.
	for _, preset := range []string{"scenarios/mixed-churn.txt", "scenarios/interop-probe.txt", "scenarios/churn.txt"} {
		steps, err := parseScenarioFile(preset)
		if err != nil {
			t.Fatalf("%s: %v", preset, err)
		}
		if len(steps) == 0 {
			t.Errorf("%s: no steps", preset)
		}
		for _, st := range steps {
			if !scenarioCommands[st.Cmd] {
				t.Errorf("%s line %d: command %q not allowed", preset, st.Line, st.Cmd)
			}
		}
	}
}

func TestScenarioRouterNameResolution(t *testing.T) {
	// Register fake routers and resolve by name and by bare ID.
	mu.Lock()
	routers = []Router{
		{ID: 1, Name: "router-i2pd-1"},
		{ID: 2, Name: "router-i2pd-2"},
	}
	mu.Unlock()

	got, err := scenarioRouterName(scenarioStep{Cmd: "pause", Args: []string{"router-i2pd-2"}})
	if err != nil || got != "router-i2pd-2" {
		t.Errorf("by name = %q, %v", got, err)
	}
	got, err = scenarioRouterName(scenarioStep{Cmd: "resume", Args: []string{"1"}})
	if err != nil || got != "router-i2pd-1" {
		t.Errorf("by ID = %q, %v", got, err)
	}
	if _, err := scenarioRouterName(scenarioStep{Cmd: "pause", Args: []string{"99"}}); err == nil {
		t.Error("unknown router must error")
	}
	if _, err := scenarioRouterName(scenarioStep{Cmd: "pause"}); err == nil {
		t.Error("missing argument must error")
	}
}
