package guard

import (
	"slices"
	"strings"
)

func (g *Guard) mcp(c call, tool string) string {
	parts := strings.SplitN(tool, "__", 3)
	if len(parts) < 3 {
		return ""
	}
	server, name := parts[1], parts[2]
	if role, ok := (*g.Roles)[c.who]; ok && !role.MCP {
		return c.who + " has no MCP access. Report what you need; the orchestrator reads platforms."
	}
	m, ok := (*g.MCP)[server]
	switch {
	case !ok:
		return ""
	case c.agent() && slices.Contains(m.MainOnly, name):
		return server + " '" + name + "' prints secrets; only the main session may call it."
	case slices.Contains(m.Never, name):
		return server + " credentialed or opaque call '" + name + "'. Never from Claude Code."
	case m.Read.match(name), !c.agent() && m.MainWrite && !m.Hand.match(name):
		return ""
	}
	return fill(m.Reason, "{server}", server, "{name}", name)
}
