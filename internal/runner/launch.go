package runner

import (
	"context"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/platform"
)

// launch starts one Agent Run. A Grok template means the agent command;
// otherwise the Claude template is used. Per-run fields (directory, prompt,
// schema, tools, log) are taken from the Claude value the caller just filled,
// which is how every Agent already prepares a run.
func launch(ctx context.Context, claude platform.ClaudeRun, grok *platform.GrokRun) (platform.RunResult, error) {
	if grok == nil {
		return claude.Run(ctx)
	}
	g := *grok
	g.Dir, g.Prompt, g.Schema, g.LogPath = claude.Dir, claude.Prompt, claude.Schema, claude.LogPath
	if len(claude.Tools) > 0 {
		g.Tools = claude.Tools
	}
	if claude.Allowed != nil {
		g.Allowed = claude.Allowed
	}
	if claude.Model != "" {
		g.Model = claude.Model
	}
	if claude.Progress != nil {
		g.Progress = claude.Progress
	}
	return g.Run(ctx)
}

func modelOf(claude platform.ClaudeRun, grok *platform.GrokRun) string {
	if grok != nil && grok.Model != "" && claude.Model == "" {
		return grok.Model
	}
	return claude.Model
}
