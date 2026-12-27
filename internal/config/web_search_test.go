package config

import (
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestWebSearchOptIn(t *testing.T) {
	cfg, err := loadEmbeddedDefaults()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.WebSearch.Provider != "" || cfg.sources["web_search.provider"] != "embedded" || slices.Contains(cfg.Tools.CoreTools, "web_search") {
		t.Fatal("web search must be off by default and outside the core schemas")
	}
	mergeConfig(cfg, mustConfig(t, "web_search: {provider: brave}"), "user")
	mergeConfig(cfg, mustConfig(t, "tools: {deferred_schemas: true}"), "project")
	if cfg.WebSearch.Provider != "brave" {
		t.Fatal("lost web_search.provider on overlay")
	}
	mergeConfig(cfg, mustConfig(t, `web_search: {provider: ""}`), "cli")
	if cfg.WebSearch.Provider != "" {
		t.Fatal("explicit opt-out ignored")
	}
}

func TestNativeWebSearchConfig(t *testing.T) {
	for _, provider := range []string{"openai", "azure", "azure-openai", "anthropic"} {
		t.Run(provider, func(t *testing.T) {
			cfg := mustConfig(t, "web_search: {provider: " + provider + "}")
			mergeConfig(cfg, mustConfig(t, "web_search: {model: search-model}"), "project")
			if cfg.WebSearch.Provider != provider || cfg.WebSearch.Model != "search-model" {
				t.Fatalf("lost native search configuration: %+v", cfg.WebSearch)
			}
		})
	}
}

func TestWebSearchRejectsUnsupportedConfig(t *testing.T) {
	for _, option := range []string{"provider: unsupported", "provider: gemini", "api_key: sensitive", "url: https://sensitive.example"} {
		var cfg Config
		err := yaml.Unmarshal([]byte("web_search: {"+option+"}"), &cfg)
		if err == nil || strings.Contains(err.Error(), "sensitive") {
			t.Fatalf("expected safe configuration error, got %v", err)
		}
	}
}
