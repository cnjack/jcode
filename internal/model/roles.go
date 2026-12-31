package model

import (
	"slices"
	"strings"

	"github.com/cnjack/jcode/internal/config"
)

// RoleTarget carries identifiers and settings only. Never put endpoint URLs,
// provider errors, custom role instructions or authentication in this type.
type RoleTarget struct {
	Role     string `json:"role"`
	Source   string `json:"source"`
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
	Status   string `json:"status"`
	Context  int    `json:"context,omitempty"`
	Effort   string `json:"effort,omitempty"`
	Tools    bool   `json:"tool_call,omitempty"`
}

func ReviewerRef(cfg *config.Config, override string) (ref, source string) {
	if ref = strings.TrimSpace(override); ref != "" && ref != SmallModelAlias {
		return ref, "explicit"
	}
	if cfg != nil {
		if strings.TrimSpace(cfg.SmallModel) != "" {
			return cfg.SmallModel, "small"
		}
		return cfg.Model, "main"
	}
	return "", "main"
}

// BackgroundRoles records the two model decisions made outside a chat turn.
// Session titles use user configuration only. Memory is scheduled once at
// startup and must not appear to follow subsequent picker changes.
type BackgroundRoles struct {
	Title        string
	Memory       string
	MemorySource string
}

func BackgroundModels(cfg *config.Config, enabled bool) BackgroundRoles {
	var b BackgroundRoles
	if enabled && config.MemoryGenerate(cfg) {
		b.Memory, b.MemorySource = cfg.Model, "startup"
		if ref := cfg.MemorySettings().Model; ref != "" {
			b.Memory, b.MemorySource = ref, "explicit"
		}
	}
	return b
}

// ModelRoles describes a built chat agent. The provider catalog is local
// metadata, not evidence that a remote endpoint accepted credentials.
func ModelRoles(cfg *config.Config, registry *ModelRegistry, limit int, bg BackgroundRoles, roles map[string]config.AgentRoleConfig) []RoleTarget {
	state, _ := config.LoadModelState()
	resolve := func(role, ref, source string) RoleTarget {
		r := RoleTarget{Role: role, Source: source, Status: "off"}
		if ref == "" {
			return r
		}
		r.Status = "missing"
		p, id, err := ParseProviderModel(ref)
		if err != nil || strings.Contains(ref, "://") || strings.ContainsAny(ref, "?#&\r\n\t") {
			return r
		}
		r.Provider, r.Model = p, id
		if role == "image" {
			return r
		}
		pc := cfg.GetProviders()[p]
		if source == "main" {
			r.Context = limit
			r.Status = "active"
		} else if pc != nil && !slices.Contains(cfg.DisabledProviders, p) {
			r.Status = "configured"
			if !ConfiguredChatModel(cfg, p, id) {
				r.Status = "unlisted"
			}
			r.Context = ResolveContextLimit(registry, cfg, p, id)
		}
		if pc != nil {
			r.Effort = pc.ReasoningEffort
			if state != nil {
				if e := state.GetEffortOverride(config.ModelRef{Provider: p, Model: id}); e != "" {
					r.Effort = e
				}
			}
		}
		if registry != nil {
			if _, m, ok := registry.LookupModel(p, id); ok && m != nil {
				r.Tools = m.ToolCall
			}
		}
		return r
	}
	main := resolve("main", cfg.Model, "main")
	copyMain := func(role string) RoleTarget { r := main; r.Role = role; return r }
	title := resolve("title", bg.Title, "small")
	if bg.Title == "" {
		title.Source = "local"
		title.Status = "local"
	}
	reviewer, source := ReviewerRef(cfg, cfg.ApprovalReviewSettings().Model)
	rows := []RoleTarget{main, copyMain("summary"), title, resolve("review", reviewer, source), copyMain("subagent"), resolve("image", cfg.ImageModel, "explicit")}
	rows = append(rows, resolve("memory", bg.Memory, bg.MemorySource))
	for _, name := range config.AgentRoleNames(roles) {
		role := "agent/" + name
		ref := strings.TrimSpace(roles[name].Model)
		switch ref {
		case "":
			rows = append(rows, copyMain(role))
		case SmallModelAlias:
			if _, _, err := ParseProviderModel(cfg.SmallModel); err != nil {
				rows = append(rows, copyMain(role))
			} else {
				rows = append(rows, resolve(role, cfg.SmallModel, "small"))
			}
		default:
			rows = append(rows, resolve(role, ref, "explicit"))
		}
	}
	return rows
}
