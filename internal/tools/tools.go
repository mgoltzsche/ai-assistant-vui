package tools

import (
	"context"
	"fmt"

	"github.com/tmc/langchaingo/llms"
)

type ToolProvider interface {
	Tools(ctx context.Context) ([]Tool, error)
}

type Tool interface {
	Definition() llms.FunctionDefinition
	Call(ctx context.Context, params string) (string, error)
}

// Unadvertised is implemented by tools that the chat loop still executes but
// that are never listed in the tool definitions of a request. The model can
// keep calling them - e.g. when it mimics a call it saw prefilled into its
// context - and gets a real result instead of an unknown-tool error, but the
// definition neither spends prompt tokens nor invites the call it would cause.
type Unadvertised interface {
	Tool

	// Unadvertised reports whether the tool must be left out of the tool
	// definitions offered to the model.
	Unadvertised() bool
}

// Advertised returns the tools to offer the model, i.e. all given tools except
// the ones reporting themselves as Unadvertised.
func Advertised(ts []Tool) []Tool {
	advertised := make([]Tool, 0, len(ts))
	for _, t := range ts {
		if u, ok := t.(Unadvertised); ok && u.Unadvertised() {
			continue
		}
		advertised = append(advertised, t)
	}

	return advertised
}

func FindByName(name string, tools []Tool) (Tool, error) {
	for _, f := range tools {
		if f.Definition().Name == name {
			return f, nil
		}
	}

	return nil, fmt.Errorf("tool %q not found", name)
}

type noop string

func Noop() ToolProvider {
	return noop("noop-tool-provider")
}

func (_ noop) Tools(_ context.Context) ([]Tool, error) {
	return nil, nil
}
