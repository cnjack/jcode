package config

import (
	"maps"
	"reflect"
	"slices"
)

// Clone snapshots mutable server settings for asynchronous use.
func (s *MCPServer) Clone() *MCPServer {
	if s == nil {
		return nil
	}
	c := *s
	c.Args = slices.Clone(s.Args)
	c.Env = slices.Clone(s.Env)
	c.Headers = maps.Clone(s.Headers)
	if s.OAuth != nil {
		oa := *s.OAuth
		oa.Scopes = slices.Clone(oa.Scopes)
		c.OAuth = &oa
	}
	return &c
}

// SameConnection checks both authority and effective transport settings. A
// newly entered global server does not yet have a serialized source tag.
func (s *MCPServer) SameConnection(other *MCPServer) bool {
	if s == nil || other == nil || s.Disabled || other.Disabled {
		return false
	}
	a, b := *s, *other
	if a.Source == "" {
		a.Source = "global"
	}
	if b.Source == "" {
		b.Source = "global"
	}
	if len(a.Args) == 0 {
		a.Args = nil
	}
	if len(b.Args) == 0 {
		b.Args = nil
	}
	if len(a.Env) == 0 {
		a.Env = nil
	}
	if len(b.Env) == 0 {
		b.Env = nil
	}
	return reflect.DeepEqual(a, b)
}
