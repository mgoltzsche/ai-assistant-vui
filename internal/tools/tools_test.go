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

func TestFindByName(t *testing.T) {
	ts := []Tool{&plainTool{name: "first"}, &plainTool{name: "last"}}

	found, err := FindByName("last", ts)
	require.NoError(t, err)
	assert.Equal(t, "last", found.Definition().Name)

	result, err := found.Call(context.Background(), "{}")
	require.NoError(t, err)
	assert.Equal(t, "last result", result)

	_, err = FindByName("unknown", ts)
	require.Error(t, err)
}
