package config

import (
	"slices"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestRuntimeToolsEmbeddedDefaults(t *testing.T) {
	cfg, err := loadEmbeddedDefaults()
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Tools.ShellFirst || !cfg.Tools.Journal || !cfg.Tools.DeferredSchemas || !cfg.Tools.LeanContext || cfg.Tools.YieldMilliseconds <= 0 || cfg.Tools.MaxBackgroundTools <= 0 || cfg.Tools.UnaryOutputTokens <= 0 {
		t.Fatalf("recovery defaults are incomplete: %+v", cfg.Tools)
	}
	want := []string{"file_read", "file_edit", "file_write", "shell", "discover_tools", "call_tool"}
	if !slices.Equal(cfg.Tools.CoreTools, want) {
		t.Fatalf("embedded core tools = %v, want %v", cfg.Tools.CoreTools, want)
	}
}

func TestRuntimeToolsOverlayReplacesCoreTools(t *testing.T) {
	base, err := loadEmbeddedDefaults()
	if err != nil {
		t.Fatal(err)
	}
	mergeConfig(base, mustConfig(t, "tools:\n  core_tools: [file_read, file_edit, codebase_search]\n"), "project")
	if want := []string{"file_read", "file_edit", "codebase_search"}; !slices.Equal(base.Tools.CoreTools, want) {
		t.Fatalf("project core tools = %v, want %v", base.Tools.CoreTools, want)
	}
	if !base.Tools.DeferredSchemas || !base.Tools.Journal {
		t.Fatal("core tool overlay changed undeclared runtime controls")
	}
}

func TestRuntimeToolsOverlayDisablesFlagsExplicitly(t *testing.T) {
	base, err := loadEmbeddedDefaults()
	if err != nil {
		t.Fatal(err)
	}
	mergeConfig(base, mustConfig(t, "tools:\n  shell_first: false\n  journal: false\n  deferred_schemas: false\n  lean_context: false\n  yield_ms: 0\n"), "project")
	if base.Tools.ShellFirst || base.Tools.Journal || base.Tools.DeferredSchemas || base.Tools.LeanContext || base.Tools.YieldMilliseconds != 0 {
		t.Fatalf("explicit recovery opt-outs lost: %+v", base.Tools)
	}
	if base.Tools.MaxBackgroundTools <= 0 {
		t.Fatal("overlay lost undeclared capacity")
	}
}

func TestRuntimeToolsRejectInvalidResourceBounds(t *testing.T) {
	for _, text := range []string{"tools:\n  yield_ms: -1\n", "tools:\n  max_background_tools: -1\n", "tools:\n  max_background_tools: 65\n"} {
		var cfg Config
		if err := yaml.Unmarshal([]byte(text), &cfg); err == nil {
			t.Fatalf("accepted invalid bounds %q", text)
		}
	}
}
