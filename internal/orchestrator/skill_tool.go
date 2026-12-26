package orchestrator

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/spawn08/chronos/engine/model"
	"github.com/spawn08/chronos/engine/tool"
	"github.com/spawn08/chronos/sdk/agent"

	"github.com/spawn08/chronos-code/internal/skills"
)

// skillToolName loads a skill's instructions on demand; the skill catalog
// pinned every turn tells the model which skills exist.
const skillToolName = "skill"

// skillTool returns the instructions of a skill a can run. Unavailable
// skills (missing required tools, model hint) are refused, as they are
// omitted from a's catalog.
func skillTool(a *agent.Agent, catalog []*skills.Skill) *tool.Definition {
	return &tool.Definition{
		Name:        skillToolName,
		Description: "Load the instructions of a skill listed in the skill catalog, by name. Follow the returned instructions for the task; files they mention are relative to base_dir when it is present.",
		Effects:     []tool.Effect{tool.EffectRead},
		Permission:  tool.PermAllow,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"name": map[string]any{"type": "string", "description": "Skill name from the skill catalog"},
			},
			"required": []string{"name"},
		},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			name, _ := args["name"].(string)
			available := skills.Available(catalog, effectiveCapabilityManifest(ctx, a))
			selected := skills.Find(available, name)
			if selected == nil {
				names := make([]string, len(available))
				for i, s := range available {
					names[i] = s.Name
				}
				return nil, fmt.Errorf("skill: no available skill named %q; available: %s", name, strings.Join(names, ", "))
			}
			result := map[string]any{"name": selected.Name, "instructions": selected.Body}
			if selected.Source != "" && !strings.HasPrefix(selected.Source, "bundled:") {
				result["base_dir"] = filepath.Dir(selected.Source)
			}
			return result, nil
		},
	}
}

// skillPins uses the same manifest for discovery as the loader does for execution.
func skillPins(ctx context.Context, a *agent.Agent, catalog []*skills.Skill) []model.Message {
	manifest := effectiveCapabilityManifest(ctx, a)
	child, _ := ctx.Value(childContextKey{}).(*childContext)
	var listing string
	var listed int
	if _, granted := manifest.Tools[skillToolName]; granted {
		available := skills.Available(catalog, manifest)
		if child != nil {
			child.skills = available
		}
		listing, listed = skills.RenderCatalog(available, skillToolName)
	}
	var pins []model.Message
	if listing != "" {
		pins = append(pins, model.Message{Role: model.RoleSystem, Name: "harness-skill-catalog", Content: listing})
	}
	size := len(listing)
	if selected, _ := ctx.Value(explicitSkillKey{}).(*skills.Skill); child == nil && selected != nil && skills.CapabilityRejection(selected, manifest) == "" {
		content := skills.Render([]*skills.Skill{selected})
		pins = append(pins, model.Message{Role: model.RoleSystem, Name: "harness-selected-skill", Content: content})
		listed++
		size += len(content)
	}
	if size == 0 {
		contextSourceOmitted(ctx, ContextSourceSkills, ContextOmittedNotSelected)
	} else {
		contextSourceSelected(ctx, ContextSourceSkills, listed, size, false)
	}
	return pins
}
