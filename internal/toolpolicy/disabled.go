package toolpolicy

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/cloudwego/eino/components/tool"
)

// Restrictions is immutable after construction. It only subtracts capabilities
// from the tools an individual mode, provider or child would otherwise get.
type Restrictions struct{ disabled map[string]struct{} }

func Disable(names []string) Restrictions {
	var p Restrictions
	for _, name := range names {
		if name = strings.TrimSpace(name); name != "" {
			if p.disabled == nil {
				p.disabled = make(map[string]struct{})
			}
			p.disabled[name] = struct{}{}
		}
	}
	return p
}

func (p Restrictions) Disabled(name string) bool {
	_, denied := p.disabled[strings.TrimSpace(name)]
	return denied
}

func (p Restrictions) Names() []string {
	names := make([]string, 0, len(p.disabled))
	for name := range p.disabled {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func (p Restrictions) Filter(ctx context.Context, candidates []tool.BaseTool) ([]tool.BaseTool, error) {
	if len(p.disabled) == 0 {
		return candidates, nil
	}
	out := make([]tool.BaseTool, 0, len(candidates))
	for _, candidate := range candidates {
		if candidate == nil {
			return nil, fmt.Errorf("tool restrictions: missing tool")
		}
		info, err := candidate.Info(ctx)
		if err != nil {
			return nil, fmt.Errorf("tool restrictions: %w", err)
		}
		if info == nil || strings.TrimSpace(info.Name) == "" {
			return nil, fmt.Errorf("tool restrictions: missing tool name")
		}
		if !p.Disabled(info.Name) {
			out = append(out, candidate)
		}
	}
	return out, nil
}
