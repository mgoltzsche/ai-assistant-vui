package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/mgoltzsche/ai-assistant-vui/internal/model"
	"github.com/mgoltzsche/ai-assistant-vui/internal/tools"
	"github.com/tmc/langchaingo/jsonschema"
	"github.com/tmc/langchaingo/llms"
)

type Agent struct {
	Name         string
	Description  string
	SystemPrompt string
	Tools        tools.ToolProvider
	LLM          LLM
	ToolLimits   model.ToolResultLimits

	// Status provides the per-request status snapshot that is injected into the
	// agent's LLM requests as a synthetic get_status tool call + result and
	// backs the get_status tool. When nil the status prefill is disabled.
	Status StatusProvider
}

func (a *Agent) Definition() llms.FunctionDefinition {
	return llms.FunctionDefinition{
		Name:        a.Name,
		Description: a.Description,
		Parameters: jsonschema.Definition{
			Type: "object",
			Properties: map[string]jsonschema.Definition{
				"prompt": {
					Type:        "string",
					Description: "The prompt providing the user request.",
				},
			},
			Required: []string{"prompt"},
		},
	}
}

func (a *Agent) AsTool(reqNum int64, ch ResponseSink) *AgentTool {
	return &AgentTool{
		Agent:      a,
		RequestNum: reqNum,
		Ch:         ch,
	}
}

func (a *Agent) invoke(ctx context.Context, prompt string, reqNum int64, ch ResponseSink) error {
	tools, err := a.Tools.Tools(ctx)
	if err != nil {
		return err
	}

	// Register the get_status tool and inject the status prefill, mirroring the
	// main completer so the agent sees fresh status without a tool round-trip.
	// The tool is registered but not advertised to the agent's model, it only
	// keeps a mimic call resolving.
	if a.Status != nil {
		tools = append(tools, &statusTool{provider: a.Status})
	}

	var transient TransientMessages
	if a.Status != nil {
		if text, ok := a.Status.Status(); ok {
			transient.Prefill = PrefillMessages(text)
		}
	}

	conv := model.NewConversation(reqNum-1, 0, a.ToolLimits) // Ephemeral agent conversation, topic fading is disabled.

	conv.AddUserRequest(llms.TextPart(prompt))

	err = a.LLM.ChatCompletion(ctx, reqNum, a.SystemPrompt, tools, conv, ch, transient)
	if err != nil {
		return err
	}

	// TODO: ensure the agent called a function, otherwise retry.

	return nil
}

type AgentTool struct {
	*Agent
	RequestNum int64
	Ch         ResponseSink
}

func (a *AgentTool) Definition() llms.FunctionDefinition {
	return llms.FunctionDefinition{
		Name:        a.Name,
		Description: a.Description,
		Parameters: jsonschema.Definition{
			Type: "object",
			Properties: map[string]jsonschema.Definition{
				"prompt": {
					Type:        "string",
					Description: "The prompt providing the user request along with the relevant context.",
				},
			},
			Required: []string{"prompt"},
		},
	}
}

func (a *AgentTool) Call(ctx context.Context, arguments string) (string, error) {
	args := map[string]any{}
	if arguments != "" {
		err := json.Unmarshal([]byte(arguments), &args)
		if err != nil {
			return "", fmt.Errorf("parse agent call arguments: %w", err)
		}
	}

	prompt, ok := args["prompt"].(string)
	if !ok || prompt == "" {
		return "", fmt.Errorf("no prompt provided for agent %s", a.Name)
	}

	err := a.invoke(ctx, prompt, a.RequestNum, a.Ch)
	if err != nil {
		return "", fmt.Errorf("run %s agent: %w", a.Name, err)
	}

	return "", &ResponseDelegated{errors.New("response delegated")}
}
