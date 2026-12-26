package eval

import (
	"fmt"
	"io/fs"
	"strings"
	"testing"

	"github.com/spawn08/chronos/engine/model"
	"gopkg.in/yaml.v3"

	"github.com/spawn08/chronos-code/internal/defaults"
)

const (
	basePromptBudget  = 800
	totalPromptBudget = 1200
	// The primary owns the general engineering contract as well as routing.
	// Mirror internal/cli.primarySystemPromptTokenBudget; specialists stay lean.
	primaryPromptBudget = 1600

	// Estimated token overhead for skills block + memory context that gets
	// appended to the system prompt at runtime. The actual size varies per
	// turn; this is the planning ceiling from PRD P1-005.
	skillsMemoryOverhead = 400
)

type agentYAML struct {
	ID           string `yaml:"id"`
	Name         string `yaml:"name"`
	SystemPrompt string `yaml:"system_prompt"`
}

func TestPromptTokenBudget(t *testing.T) {
	counter := model.NewTokenCounter("claude-sonnet-4-6")

	entries, err := fs.ReadDir(defaults.FS, "agents")
	if err != nil {
		t.Fatalf("read embedded agents dir: %v", err)
	}

	if len(entries) == 0 {
		t.Fatal("no agent YAML files found in embedded defaults")
	}

	var summary strings.Builder
	fmt.Fprintf(&summary, "\n%-15s %8s %8s %s\n", "AGENT", "BASE", "TOTAL", "STATUS")
	fmt.Fprintf(&summary, "%s\n", strings.Repeat("-", 50))

	allPassed := true
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".yaml") {
			continue
		}
		data, err := defaults.ReadFile("agents/" + entry.Name())
		if err != nil {
			t.Errorf("read %s: %v", entry.Name(), err)
			continue
		}
		var ag agentYAML
		if err := yaml.Unmarshal(data, &ag); err != nil {
			t.Errorf("parse %s: %v", entry.Name(), err)
			continue
		}
		if ag.SystemPrompt == "" {
			t.Errorf("agent %s (%s) has no system_prompt", ag.ID, entry.Name())
			continue
		}

		baseTokens := counter.CountString(ag.SystemPrompt)
		totalTokens := baseTokens + skillsMemoryOverhead
		baseBudget, totalBudget := basePromptBudget, totalPromptBudget
		if ag.ID == "chronos-code" {
			baseBudget = primaryPromptBudget
			totalBudget = primaryPromptBudget + skillsMemoryOverhead
		}

		status := "OK"
		if baseTokens > baseBudget {
			status = fmt.Sprintf("OVER BASE (%d > %d)", baseTokens, baseBudget)
			allPassed = false
		}
		if totalTokens > totalBudget {
			status = fmt.Sprintf("OVER TOTAL (%d > %d)", totalTokens, totalBudget)
			allPassed = false
		}

		fmt.Fprintf(&summary, "%-15s %8d %8d %s\n", ag.ID, baseTokens, totalTokens, status)

		t.Run(ag.ID+"/base", func(t *testing.T) {
			if baseTokens > baseBudget {
				t.Errorf("system prompt is %d tokens, budget is %d", baseTokens, baseBudget)
			}
		})
		t.Run(ag.ID+"/total", func(t *testing.T) {
			if totalTokens > totalBudget {
				t.Errorf("system prompt (%d) + overhead (%d) = %d tokens, budget is %d",
					baseTokens, skillsMemoryOverhead, totalTokens, totalBudget)
			}
		})
	}

	t.Log(summary.String())

	if !allPassed {
		t.Log("To fix: shorten the system_prompt in the agent's YAML under internal/defaults/agents/")
	}
}

// The shared standing policy travels alongside the primary agent on every
// request. A per-agent ceiling alone misses growth in that second prompt.
func TestInteractivePolicyBudget(t *testing.T) {
	counter := model.NewTokenCounter("claude-sonnet-4-6")
	total := 0
	for _, path := range []string{"agents/chronos-code.yaml", "context-engineering.yaml"} {
		data, err := defaults.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var policy agentYAML
		if err := yaml.Unmarshal(data, &policy); err != nil || policy.SystemPrompt == "" {
			t.Fatalf("missing policy in %s: %v", path, err)
		}
		total += counter.CountString(policy.SystemPrompt)
	}
	t.Logf("combined interactive policy = %d estimated tokens", total)
	if total > 850 {
		t.Errorf("combined interactive policy = %d estimated tokens; budget 850", total)
	}
}
