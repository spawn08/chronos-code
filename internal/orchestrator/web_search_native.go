package orchestrator

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"unicode"

	"github.com/spawn08/chronos-code/internal/auth"
	"github.com/spawn08/chronos-code/internal/config"
	"github.com/spawn08/chronos/sdk/agent"
)

const (
	openAISearchBase    = "https://api.openai.com/v1"
	anthropicSearchBase = "https://api.anthropic.com/v1"
)

var (
	searchModelID   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,199}$`)
	azureSearchHost = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*\.openai\.azure\.com$`)
)

type nativeSearch struct {
	provider, label, endpoint, model, key string
}

func resolveNativeSearch(cfg *config.Config) (nativeSearch, bool) {
	return nativeSearchForConfig(cfg, auth.NewStore())
}

func nativeSearchForConfig(cfg *config.Config, store *auth.Store) (nativeSearch, bool) {
	provider := auth.CanonicalProvider(cfg.WebSearch.Provider)
	b := nativeSearch{provider: provider}
	var base string
	var keyVars []string
	switch provider {
	case "openai":
		b.label, base, keyVars = "OpenAI", openAISearchBase, []string{"OPENAI_API_KEY"}
	case "azure":
		b.label, keyVars = "Azure OpenAI", []string{"AZURE_OPENAI_API_KEY"}
	case "anthropic":
		b.label, base, keyVars = "Anthropic", anthropicSearchBase, []string{"ANTHROPIC_API_KEY"}
	default:
		return nativeSearch{}, false
	}

	matches := func(mc agent.ModelConfig) bool {
		return auth.CanonicalProvider(mc.Provider) == provider
	}
	var defaults, primary agent.ModelConfig
	if cfg.Defaults != nil && matches(cfg.Defaults.Model) {
		defaults = cfg.Defaults.Model
	}
	if _, model, _, _ := cfg.PrimaryAgentModel(); matches(model) {
		primary = model
	}
	baseURL := firstSearchSetting(primary.BaseURL, defaults.BaseURL)
	for name, override := range cfg.Providers {
		if matches(agent.ModelConfig{Provider: name}) && override.BaseURL != "" {
			baseURL = override.BaseURL
			break
		}
	}

	b.model = firstSearchSetting(cfg.WebSearch.Model, primary.Model, defaults.Model)
	if provider == "azure" {
		stored := auth.StoredAzureSettings(store)
		b.model = firstSearchSetting(cfg.WebSearch.Model, primary.Deployment, primary.Model, defaults.Deployment, defaults.Model,
			os.Getenv("AZURE_OPENAI_DEPLOYMENT"), stored.Deployment)
		b.endpoint = azureSearchEndpoint(firstSearchSetting(primary.Endpoint, defaults.Endpoint, baseURL,
			os.Getenv("AZURE_OPENAI_ENDPOINT"), os.Getenv("AZURE_OPENAI_BASE_URL"), stored.Endpoint))
	} else {
		if provider == "anthropic" {
			baseURL = firstSearchSetting(baseURL, os.Getenv("ANTHROPIC_BASE_URL"))
		}
		// Do not reuse credentials scoped to a proxy or gateway at a different host.
		if firstSearchSetting(primary.Endpoint, defaults.Endpoint) != "" ||
			baseURL != "" && strings.TrimRight(baseURL, "/") != base {
			return nativeSearch{}, false
		}
		switch provider {
		case "openai":
			b.endpoint = base + "/responses"
		case "anthropic":
			b.endpoint = base + "/messages"
		}
	}
	if b.endpoint == "" || !searchModelID.MatchString(b.model) {
		return nativeSearch{}, false
	}

	b.key = firstSearchSetting(primary.APIKey, defaults.APIKey)
	for _, name := range keyVars {
		b.key = firstSearchSetting(b.key, os.Getenv(name))
	}
	// Unlike normal model auth, do not inspect CLI subscriptions, resolve
	// gateway tokens or refresh OAuth while registering the search tool.
	if b.key == "" {
		if cred, err := store.Load(provider); err == nil && cred.Method == auth.MethodAPIKey {
			b.key = strings.TrimSpace(cred.APIKey)
		}
	}
	if b.key == "" || strings.HasPrefix(b.key, "sk-ant-oat") || strings.Contains(b.endpoint, b.key) || strings.Contains(b.model, b.key) {
		return nativeSearch{}, false
	}
	return b, true
}

func firstSearchSetting(values ...string) string {
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}

func azureSearchEndpoint(endpoint string) string {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		u.RawPath != "" || !azureSearchHost.MatchString(strings.ToLower(u.Host)) {
		return ""
	}
	switch strings.TrimRight(u.Path, "/") {
	case "", "/openai/v1", "/openai/v1/responses":
		return "https://" + u.Host + "/openai/v1/responses"
	default:
		return ""
	}
}

func (b nativeSearch) search(ctx context.Context, client *http.Client, query string) (any, error) {
	prompt := "Search the public web for the following query and return relevant sources with citations:\n" + query
	body := map[string]any{"model": b.model}
	headers := make(http.Header)
	switch b.provider {
	case "openai", "azure":
		body["input"] = prompt
		body["tools"] = []map[string]string{{"type": "web_search"}}
		body["store"] = false
		body["max_output_tokens"] = 2048
		if b.provider == "azure" {
			headers.Set("api-key", b.key)
		} else {
			headers.Set("Authorization", "Bearer "+b.key)
		}
	case "anthropic":
		body["messages"] = []map[string]string{{"role": "user", "content": prompt}}
		body["tools"] = []map[string]any{{"type": "web_search_20250305", "name": "web_search", "max_uses": 1}}
		body["max_tokens"] = 1024
		headers.Set("x-api-key", b.key)
		headers.Set("anthropic-version", "2023-06-01")
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("web_search: could not encode request")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("web_search: could not prepare request")
	}
	req.Header = headers
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	data, err := readSearchResponse(ctx, client, req, b.label)
	if err != nil {
		return nil, err
	}
	return b.citations(data)
}

type searchCitation struct {
	Type, URL, Title string
	CitedText        string `json:"cited_text"`
}

func (b nativeSearch) citations(data []byte) (any, error) {
	// Extract only structured source metadata, never model-generated prose,
	// provider HTML, encrypted content or error details.
	var resp struct {
		Status string
		Output []struct {
			Type, Status string
			Content      []struct {
				Type        string
				Annotations []searchCitation
			}
		}
		Content []struct {
			Type      string
			Citations []searchCitation
		}
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, fmt.Errorf("web_search: invalid response")
	}
	var citations []searchCitation
	switch b.provider {
	case "openai", "azure":
		searched := false
		for _, item := range resp.Output {
			if item.Type == "web_search_call" && item.Status == "completed" {
				searched = true
			}
			if item.Type != "message" {
				continue
			}
			for _, block := range item.Content {
				if block.Type == "output_text" {
					for _, c := range block.Annotations {
						if c.Type == "url_citation" {
							citations = append(citations, c)
						}
					}
				}
			}
		}
		if !searched || resp.Status != "completed" {
			citations = nil
		}
	case "anthropic":
		for _, block := range resp.Content {
			if block.Type == "text" {
				for _, c := range block.Citations {
					if c.Type == "web_search_result_location" {
						citations = append(citations, c)
					}
				}
			}
		}
	}
	results := make([]map[string]string, 0, maxSearchResults)
	seen := make(map[string]bool)
	for _, c := range citations {
		if seen[c.URL] || len(c.URL) > 2048 || strings.IndexFunc(c.URL, unicode.IsSpace) >= 0 ||
			strings.Contains(c.URL, b.key) || strings.Contains(c.Title, b.key) || strings.Contains(c.CitedText, b.key) {
			continue
		}
		u, err := url.Parse(c.URL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil {
			continue
		}
		seen[c.URL] = true
		results = append(results, map[string]string{
			"url": c.URL, "title": validPrefix(strings.TrimSpace(c.Title), 200),
			"snippet": validPrefix(strings.TrimSpace(c.CitedText), 500),
		})
		if len(results) == maxSearchResults {
			break
		}
	}
	if len(results) == 0 {
		return nil, fmt.Errorf("web_search: %s returned no usable web citations", b.label)
	}
	return map[string]any{"results": results}, nil
}
