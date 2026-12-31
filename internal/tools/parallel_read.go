package tools

import (
	"encoding/json"
	"strings"
)

// ParallelRead opts these tools into the read-only part of a model batch.
// Approval exemptions alone do not imply a call is free of side effects.
func (*readTool) ParallelRead(string) bool { return true }
func (*grepTool) ParallelRead(string) bool { return true }
func (*globTool) ParallelRead(string) bool { return true }

func (s *subagentTool) ParallelRead(arguments string) bool {
	var input subagentInput
	if json.Unmarshal([]byte(arguments), &input) != nil || input.RunInBackground {
		return false
	}
	role := strings.TrimSpace(input.AgentType)
	if role == "" {
		role = AgentTypeExplore
	}
	_, custom := s.deps.AgentRoles[role]
	return !custom && role == AgentTypeExplore
}
