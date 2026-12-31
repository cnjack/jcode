package command

import (
	"context"
	"fmt"
	"sort"

	"github.com/cloudwego/eino/adk"
	einomodel "github.com/cloudwego/eino/components/model"

	"github.com/cloudwego/eino/components/tool"

	"github.com/cnjack/jcode/internal/agent"
	"github.com/cnjack/jcode/internal/config"
	"github.com/cnjack/jcode/internal/model"
	"github.com/cnjack/jcode/internal/providertools"
	"github.com/cnjack/jcode/internal/toolpolicy"
	"github.com/cnjack/jcode/internal/tools"
	"github.com/cnjack/jcode/internal/web"
)

// describeAgent projects the actual candidate list, including the eager
// path where a transport may have local extension tools outside the catalog.
func describeAgent(ctx context.Context, cfg *config.Config, registry *model.ModelRegistry, limit int,
	bg model.BackgroundRoles, roles map[string]config.AgentRoleConfig, eager []tool.BaseTool, plan *agent.ToolPlan) (web.AgentProfile, error) {
	deny := toolpolicy.Disable(cfg.DisabledTools)
	p := web.AgentProfile{Roles: model.ModelRoles(cfg, registry, limit, bg, roles), Disabled: deny.Names(), Tools: []web.RuntimeTool{}}
	add := func(name, source, exposure, approval string) {
		if deny.Disabled(name) || (exposure == "deferred" && deny.Disabled("tool_search")) {
			return
		}
		p.Tools = append(p.Tools, web.RuntimeTool{Name: name, Source: source, Exposure: exposure, Approval: approval})
	}
	if plan != nil {
		for _, d := range plan.Direct {
			add(d.Name, d.Source, "direct", d.ApprovalClass)
		}
		n := len(p.Tools)
		for _, d := range plan.Deferred {
			add(d.Name, d.Source, "deferred", d.ApprovalClass)
		}
		if len(p.Tools) > n {
			add("tool_search", "builtin", "direct", "read")
		}
	} else {
		for i, t := range eager {
			name, err := commandCandidateName(ctx, t, "runtime", i)
			if err != nil {
				return p, err
			}
			if server, ok := tools.MCPServerForTool(name); ok {
				add(name, "mcp:"+server, "direct", "mcp_unknown")
				continue
			}
			policy, ok := commandToolPolicies[name]
			if !ok {
				add(name, "extension", "direct", "unknown")
				continue
			}
			add(name, policy.source, "direct", policy.approvalClass)
		}
	}
	sort.Slice(p.Tools, func(i, j int) bool { return p.Tools[i].Name < p.Tools[j].Name })
	for i, r := range p.Roles {
		if r.Role != "image" || r.Status == "off" {
			continue
		}
		if _, err := providertools.ResolveImageRuntime(cfg); err == nil {
			p.Roles[i].Status = "configured"
		}
	}
	// Tool provenance from the runtime has precedence over a familiar name.
	if len(p.Tools) > 0 && len(p.Roles) > 0 {
		p.Roles[0].Tools = true
	}
	return p, nil
}

// buildWebAgent uses one catalog snapshot both to build the executable agent
// and to describe it. A nil capture target skips interactive presentation.
func buildWebAgent(ctx context.Context, cm einomodel.ToolCallingChatModel, agentCfg *config.Config, registry *model.ModelRegistry,
	ctxLimit int, bg model.BackgroundRoles, taskPwd string, profiles *web.AgentProfiles, planMode bool,
	toolList, currentMCPTools []tool.BaseTool, prompt string, approvalFn agent.ApprovalFunc,
	middlewares, handlers []adk.ChatModelAgentMiddleware) (*adk.ChatModelAgent, error) {
	var publishedPlan *agent.ToolPlan
	finish := func(ag *adk.ChatModelAgent, buildErr error) (*adk.ChatModelAgent, error) {
		if buildErr != nil || ag == nil || profiles == nil {
			return ag, buildErr
		}
		p, profileErr := describeAgent(ctx, agentCfg, registry, ctxLimit, bg, config.LoadAgentRoles(taskPwd), toolList, publishedPlan)
		if profileErr != nil {
			return nil, fmt.Errorf("agent profile: %w", profileErr)
		}
		profiles.Record(ag, p)
		return ag, nil
	}
	allowMCP := !planMode
	if !config.ToolSearchEnabled(agentCfg) {
		// Preserve the eager/static path. Plan mode has never exposed MCP
		// tools, while normal mode appends the captured MCP generation.
		if allowMCP {
			toolList = append(toolList, currentMCPTools...)
		}
		return finish(agent.NewAgent(ctx, cm, toolList, prompt, approvalFn, middlewares, handlers, agent.WithDisabledTools(agentCfg.DisabledTools)))
	}

	toolMode := agent.ToolModeNormal
	if planMode {
		toolMode = agent.ToolModePlan
	}
	toolPlan, err := buildCommandToolPlan(
		ctx,
		toolList,
		currentMCPTools,
		agent.ToolTransportWeb,
		toolMode,
	)
	if err != nil {
		return nil, fmt.Errorf("build web tool plan: %w", err)
	}
	publishedPlan = &toolPlan
	return finish(agent.NewAgentWithToolPlan(
		ctx,
		cm,
		toolPlan,
		prompt,
		approvalFn,
		middlewares,
		handlers,
		agent.WithDisabledTools(agentCfg.DisabledTools),
	))
}
