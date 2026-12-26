package tui

import (
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/spawn08/chronos-code/internal/modelinfo"
)

const maxCommandCompletions = 5

var mcpSubcommands = []string{"/mcp connect"}

// inputCompletions returns fuzzy matches for commands, explicit skill
// invocations, agent mentions, file mentions, and command arguments.
func inputCompletions(input string, agents, subagents, skillNames, files, mcpServers, models []string) []string {
	_, query := completionSpan(input)
	if strings.HasPrefix(query, "@") {
		return atCompletions(query, agents, files)
	}

	var candidates []string
	switch {
	case strings.HasPrefix(input, "/think") && (input == "/think" || strings.HasPrefix(input, "/think ")):
		rest := strings.TrimSpace(strings.TrimPrefix(input, "/think"))
		if strings.ContainsAny(rest, " \t\n") {
			return nil
		}
		for _, name := range []string{"auto", "off", "low", "medium", "high", "xhigh", "max"} {
			candidates = append(candidates, "/think "+name)
		}
		candidates = append(candidates, "/think")
	case strings.HasPrefix(input, "/model "):
		for _, name := range models {
			candidates = append(candidates, "/model "+name)
		}
		if len(candidates) == 0 {
			return nil
		}
	case strings.HasPrefix(input, "/learn") && (input == "/learn" || strings.HasPrefix(input, "/learn ")):
		rest := strings.TrimSpace(strings.TrimPrefix(input, "/learn"))
		if strings.ContainsAny(rest, " \t\n") {
			return nil
		}
		for _, name := range []string{"list", "accept", "reject"} {
			candidates = append(candidates, "/learn "+name)
		}
		candidates = append(candidates, "/learn")
	case strings.HasPrefix(input, "/copy") && (input == "/copy" || strings.HasPrefix(input, "/copy ")):
		rest := strings.TrimSpace(strings.TrimPrefix(input, "/copy"))
		if strings.ContainsAny(rest, " \t\n") {
			return nil
		}
		for _, name := range []string{"last", "visible", "all", "code"} {
			candidates = append(candidates, "/copy "+name)
		}
		candidates = append(candidates, "/copy")
	case strings.HasPrefix(input, "/mcp connect") && (input == "/mcp connect" || strings.HasPrefix(input, "/mcp connect ")):
		rest := strings.TrimSpace(strings.TrimPrefix(input, "/mcp connect"))
		if strings.ContainsAny(rest, " \t\n") {
			return nil
		}
		for _, name := range mcpServers {
			candidates = append(candidates, "/mcp connect "+name)
		}
		if len(candidates) == 0 {
			candidates = append(candidates, "/mcp connect")
		}
	case strings.HasPrefix(input, "/agent ") && !strings.ContainsAny(strings.TrimPrefix(input, "/agent "), " \t\n"):
		for _, name := range agents {
			candidates = append(candidates, "/agent "+name)
		}
	case strings.HasPrefix(input, "/subagent ") && !strings.ContainsAny(strings.TrimPrefix(input, "/subagent "), " \t\n"):
		for _, name := range subagents {
			candidates = append(candidates, "/subagent "+name+" ")
		}
	case strings.HasPrefix(input, "/") && !strings.ContainsAny(input, " \t\n"):
		candidates = append(candidates, paletteCommands...)
		candidates = append(candidates, mcpSubcommands...)
		for _, name := range skillNames {
			candidates = append(candidates, "/"+name)
		}
	default:
		return nil
	}
	needle := strings.ToLower(input)
	if strings.HasPrefix(input, "/model ") {
		needle = normalizeModelQuery(needle)
	}
	return rankCompletions(candidates, needle)
}

// modelProviderAliases are spellings people type for the azure provider.
// Candidates always use the canonical "azure", so without this a query such
// as "/model azure-openai" or "/model azure openai" matches nothing.
var modelProviderAliases = []string{"azure-openai", "azure_openai", "azure openai", "azureopenai"}

// normalizeModelQuery rewrites a leading provider alias in a lowercased
// "/model <query>" input to the canonical provider name.
func normalizeModelQuery(input string) string {
	rest := strings.TrimPrefix(input, "/model ")
	trimmed := strings.TrimLeft(rest, " \t")
	for _, alias := range modelProviderAliases {
		if !strings.HasPrefix(trimmed, alias) {
			continue
		}
		tail := trimmed[len(alias):]
		if tail != "" && tail[0] != ' ' && tail[0] != '\t' {
			continue
		}
		return "/model azure" + tail
	}
	return input
}

func atCompletions(query string, agents, files []string) []string {
	needle := strings.TrimPrefix(query, "@")
	var out []string
	if !strings.ContainsAny(needle, "/.") {
		var agentCandidates []string
		for _, name := range agents {
			agentCandidates = append(agentCandidates, "@"+name+" ")
		}
		out = append(out, rankCompletions(agentCandidates, strings.ToLower(query))...)
	}
	for _, file := range fileMentionCandidates(needle, files) {
		duplicate := false
		for _, existing := range out {
			if existing == file {
				duplicate = true
				break
			}
		}
		if !duplicate {
			out = append(out, file)
		}
	}
	if len(out) > maxCommandCompletions {
		out = out[:maxCommandCompletions]
	}
	return out
}

func rankCompletions(candidates []string, needle string) []string {
	type match struct {
		command string
		score   int
	}
	var matches []match
	for _, command := range candidates {
		score := fuzzyCommandScore(strings.ToLower(command), needle)
		if score >= 0 {
			matches = append(matches, match{command: command, score: score})
		}
	}
	sort.SliceStable(matches, func(i, j int) bool {
		if matches[i].score != matches[j].score {
			return matches[i].score < matches[j].score
		}
		return len(matches[i].command) < len(matches[j].command)
	})
	limit := len(matches)
	if limit > maxCommandCompletions {
		limit = maxCommandCompletions
	}
	result := make([]string, limit)
	for i := 0; i < limit; i++ {
		result[i] = matches[i].command
	}
	return result
}

func fileMentionCandidates(needle string, files []string) []string {
	if len(files) == 0 {
		return nil
	}
	if needle == "" {
		limit := maxCommandCompletions
		if limit > len(files) {
			limit = len(files)
		}
		out := make([]string, limit)
		for i := 0; i < limit; i++ {
			out[i] = "@" + filepath.ToSlash(files[i])
		}
		return out
	}
	needle = strings.ToLower(needle)
	type match struct {
		path  string
		score int
	}
	matches := make([]match, 0, maxCommandCompletions*4)
	prefixHits := 0
	for _, file := range files {
		path := filepath.ToSlash(file)
		lower := strings.ToLower(path)
		base := strings.ToLower(filepath.Base(path))
		score := filePrefixScore(base, lower, needle)
		if score < 0 {
			if prefixHits >= maxCommandCompletions {
				continue
			}
			score = fuzzyCommandScore(lower, needle)
			if score < 0 {
				continue
			}
		}
		matches = append(matches, match{path: path, score: score})
		if score <= 1 {
			prefixHits++
		}
	}
	sort.SliceStable(matches, func(i, j int) bool {
		if matches[i].score != matches[j].score {
			return matches[i].score < matches[j].score
		}
		if len(matches[i].path) != len(matches[j].path) {
			return len(matches[i].path) < len(matches[j].path)
		}
		return matches[i].path < matches[j].path
	})
	limit := len(matches)
	if limit > maxCommandCompletions {
		limit = maxCommandCompletions
	}
	out := make([]string, limit)
	for i := 0; i < limit; i++ {
		out[i] = "@" + matches[i].path
	}
	return out
}

func filePrefixScore(base, lower, needle string) int {
	if base == needle || lower == needle {
		return 0
	}
	if strings.HasPrefix(base, needle) || strings.HasPrefix(lower, needle) {
		return 1
	}
	return -1
}

func (m *appModel) inputCompletions() []string {
	value := m.input.Value()
	if m.completionCached && m.completionCacheKey == value {
		return m.completionCache
	}
	out := m.computeInputCompletions(value)
	m.completionCacheKey = value
	m.completionCache = out
	m.completionCached = true
	return out
}

func (m *appModel) computeInputCompletions(value string) []string {
	if m.orch == nil {
		return inputCompletions(value, nil, nil, nil, nil, nil, nil)
	}
	_, query := completionSpan(value)
	at := strings.HasPrefix(query, "@")
	slash := strings.HasPrefix(value, "/")
	if !at && !slash {
		return nil
	}

	var agents, subagents, skillNames, files, mcpServers, models []string
	if at || strings.HasPrefix(value, "/agent ") || strings.HasPrefix(value, "/subagent ") {
		agents = m.orch.ListAgents()
	}
	if strings.HasPrefix(value, "/subagent ") {
		subagents = m.orch.ListSubagents()
	}
	if slash && !strings.ContainsAny(value, " \t\n") {
		for _, skill := range m.orch.ListSkills() {
			skillNames = append(skillNames, skill.Name)
		}
	}
	if at {
		if ws := m.orch.Workspace(); ws != nil {
			files = ws.Files
		}
	}
	if strings.HasPrefix(value, "/mcp") {
		for _, status := range m.orch.MCPStatuses() {
			mcpServers = append(mcpServers, status.Name)
		}
	}
	if strings.HasPrefix(value, "/model ") {
		models = m.modelCompletionValues()
	}
	return inputCompletions(value, agents, subagents, skillNames, files, mcpServers, models)
}

func (m *appModel) modelCompletionValues() []string {
	list := mergeLiveModelInfos(modelinfo.All(), m.liveModels)
	if m.orch != nil {
		authorized := m.authorizedProviderNames()
		if len(authorized) > 0 {
			list = filterByProviders(list, authorized)
		}
	}
	out := make([]string, 0, len(list))
	for _, info := range list {
		out = append(out, info.Provider+" "+info.Model)
	}
	return out
}

func commandCompletions(input string) []string {
	if !strings.HasPrefix(input, "/") || strings.ContainsAny(input, " \t\n") {
		return nil
	}
	return inputCompletions(input, nil, nil, nil, nil, nil, nil)
}

func fuzzyCommandScore(candidate, query string) int {
	if candidate == query {
		return 0
	}
	if strings.HasPrefix(candidate, query) {
		return 1
	}

	queryIdx := 0
	gaps := 0
	for candidateIdx := 0; candidateIdx < len(candidate) && queryIdx < len(query); candidateIdx++ {
		if candidate[candidateIdx] == query[queryIdx] {
			queryIdx++
		} else if queryIdx > 0 {
			gaps++
		}
	}
	if queryIdx != len(query) {
		return -1
	}
	return 2 + gaps
}

// mergeLiveModelInfos replaces list's entries for each provider in live with
// that provider's live model IDs, so completions offer a provider's real
// models rather than only its generic examples. Azure deployment names are
// the user's own choice, so the AZURE_OPENAI_DEPLOYMENT entry that
// modelinfo.All adds is kept even when the live list omits it.
func mergeLiveModelInfos(list []modelinfo.Info, live map[string][]modelinfo.Info) []modelinfo.Info {
	if len(live) == 0 {
		return list
	}
	deployment := strings.TrimSpace(os.Getenv("AZURE_OPENAI_DEPLOYMENT"))
	out := make([]modelinfo.Info, 0, len(list))
	seen := make(map[[2]string]bool, len(list))
	for _, info := range list {
		if _, replaced := live[info.Provider]; replaced && !(info.Provider == "azure" && info.Model == deployment && deployment != "") {
			continue
		}
		out = append(out, info)
		seen[[2]string{info.Provider, info.Model}] = true
	}
	providers := make([]string, 0, len(live))
	for provider := range live {
		providers = append(providers, provider)
	}
	sort.Strings(providers)
	for _, provider := range providers {
		for _, info := range live[provider] {
			key := [2]string{info.Provider, info.Model}
			if !seen[key] {
				seen[key] = true
				out = append(out, info)
			}
		}
	}
	return out
}
