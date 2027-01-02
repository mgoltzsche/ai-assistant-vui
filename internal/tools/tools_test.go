package tools

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tmc/langchaingo/llms"
)

// plainTool is an ordinary tool that is offered to the model.
type plainTool struct{ name string }

func (t *plainTool) Definition() llms.FunctionDefinition {
	return llms.FunctionDefinition{Name: t.name, Description: "a plain tool"}
}

func (t *plainTool) Call(context.Context, string) (string, error) { return t.name + " result", nil }

// hiddenTool is a tool the chat loop executes but never advertises.
type hiddenTool struct{ plainTool }

func (t *hiddenTool) Unadvertised() bool { return true }

func TestAdvertisedDropsHiddenTools(t *testing.T) {
	ts := []Tool{
		&plainTool{name: "first"},
		&hiddenTool{plainTool{name: "get_status"}},
		&plainTool{name: "last"},
	}

	names := func(ts []Tool) []string {
		out := make([]string, 0, len(ts))
		for _, tl := range ts {
			out = append(out, tl.Definition().Name)
		}
		return out
	}

	assert.Equal(t, []string{"first", "last"}, names(Advertised(ts)),
		"hidden tools are left out while the order of the others is kept")

	// The input list is not modified: the hidden tool stays callable.
	assert.Equal(t, []string{"first", "get_status", "last"}, names(ts))
}

func TestAdvertisedWithoutTools(t *testing.T) {
	assert.Empty(t, Advertised(nil))
	assert.Empty(t, Advertised([]Tool{}))
}

// TestAdvertisedKeepsToolsCallable verifies that hiding a tool does not remove
// it: a model that calls it anyway still resolves it by name.
func TestAdvertisedKeepsToolsCallable(t *testing.T) {
	hidden := &hiddenTool{plainTool{name: "get_status"}}

	found, err := FindByName("get_status", []Tool{&plainTool{name: "other"}, hidden})
	require.NoError(t, err)

	result, err := found.Call(context.Background(), "{}")
	require.NoError(t, err)
	assert.Equal(t, "get_status result", result)
}
