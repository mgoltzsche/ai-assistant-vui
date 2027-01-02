package vui

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/mgoltzsche/ai-assistant-vui/internal/chat"
	"github.com/mgoltzsche/ai-assistant-vui/internal/model"
	"github.com/mgoltzsche/ai-assistant-vui/internal/soundgen"
	"github.com/mgoltzsche/ai-assistant-vui/internal/stt"
	"github.com/mgoltzsche/ai-assistant-vui/internal/tools/mcp"
	"github.com/mgoltzsche/ai-assistant-vui/internal/tts"
	"github.com/mgoltzsche/ai-assistant-vui/internal/wakeword"
	"github.com/mgoltzsche/ai-assistant-vui/pkg/config"
)

type AudioMessage = model.AudioMessage
type Event = model.Event

func AudioPipeline(ctx context.Context, cfg config.Configuration, mcpServers mcp.Servers, input <-chan AudioMessage) (<-chan Event, *model.Conversation, error) {
	notification := soundgen.Notification{
		Name:   cfg.Notification.Sound,
		Volume: cfg.Notification.Volume,
	}
	if err := notification.Validate(); err != nil {
		return nil, nil, err
	}

	ctx, cancel := context.WithCancel(ctx)
	go func() {
		<-ctx.Done()
		cancel()
	}()

	systemPrompt := renderPromptTemplate(strings.Join(cfg.Prompt, "\n"), cfg.WakeWord)
	toolLimits := model.ToolResultLimits{
		MaxChars:      cfg.MaxToolResultChars,
		MaxTotalChars: cfg.MaxToolResultsTotalChars,
	}
	conversation := model.NewConversation(1, time.Duration(cfg.TopicFadeDuration), toolLimits)
	tools, err := mcp.ToolProvider(mcpServers, cfg.Tools)
	if err != nil {
		return nil, nil, fmt.Errorf("init main tools: %w", err)
	}

	wakewordFilter := &wakeword.Filter{
		WakeWord: cfg.WakeWord,
	}
	httpClient := &http.Client{Timeout: 90 * time.Second}
	transcriber := &stt.Transcriber{
		Service: &stt.Client{
			URL:    cfg.ServerURL,
			Model:  cfg.STT.Model,
			APIKey: cfg.APIKey,
			Client: httpClient,
		},
	}
	requester := &chat.Requester{Notification: notification}
	llmConfig := chat.LLMConfig{
		ServerURL:  cfg.ServerURL,
		APIKey:     cfg.APIKey,
		Model:      cfg.Chat.Model,
		HTTPClient: httpClient,
	}
	llm := chat.LLM{
		LLMConfig:   llmConfig,
		Temperature: cfg.Chat.Temperature,
		MaxTokens:   cfg.MaxCompletionTokens,
		MaxTurns:    5,
	}

	// Build the status provider that injects fresh status (currently the current
	// time) into every request. New statuses are added by passing more providers
	// to chat.NewStatusProvider.
	// The status prompt instruction is only wired together with a status
	// provider: it describes the status note, so it must never appear without it.
	var statusProvider chat.StatusProvider
	var statusPrompt string
	if cfg.Status.Enabled {
		timeProvider := chat.NewTimeStatusProvider()
		timeProvider.Format = cfg.Status.TimeFormat
		statusProvider = chat.NewStatusProvider(timeProvider)
		statusPrompt = renderPromptTemplate(cfg.Status.Prompt, cfg.WakeWord)
	}

	agents := make([]chat.Agent, len(cfg.Agents))
	for i, a := range cfg.Agents {
		agentTools, err := mcp.ToolProvider(mcpServers, a.Tools)
		if err != nil {
			return nil, nil, fmt.Errorf("init %s agent tools: %w", a.Name, err)
		}

		agents[i] = chat.Agent{
			Name:         a.Name,
			Description:  a.Description,
			Tools:        agentTools,
			SystemPrompt: renderPromptTemplate(strings.Join(a.Prompt, "\n"), cfg.WakeWord),
			LLM:          llm,
			ToolLimits:   toolLimits,
			Status:       statusProvider,
		}
	}

	chatCompleter := &chat.Completer{
		LLM: llm,
		Compaction: &chat.ConversationCompaction{
			LLMConfig: llmConfig,
			Retries:   cfg.CompactionRetries,
		},
		Tools:        tools,
		SystemPrompt: systemPrompt,
		IntroPrompt:  renderPromptTemplate(cfg.IntroPrompt, cfg.WakeWord),
		WakeWord:     cfg.WakeWord,
		StatusPrompt: statusPrompt,
		Agents:       agents,
		Status:       statusProvider,
	}
	/*conversationAgent := &chat.ConversationAgent{
		Completer: chatCompleter,
		//DelegationKeyword: delegationKeyword,
		ToolAgent: chatCompleter,
	}
	conversationAgent.Completer.Functions = functions.Noop()*/
	speechGen := &tts.SpeechGenerator{
		Service: &tts.Client{
			URL:        cfg.ServerURL,
			Model:      cfg.TTS.Model,
			Voice:      cfg.TTS.Voice,
			Lang:       cfg.TTS.Lang,
			DetectLang: cfg.TTS.LangDetect,
			LangModels: ttsLangModels(cfg.TTS.LangModels),
			APIKey:     cfg.APIKey,
			Client:     httpClient,
		},
	}

	signals, input := splitChannel(input, func(msg AudioMessage) bool { return msg.Signal != "" })
	audioInput, textInput := splitChannel(input, func(msg AudioMessage) bool { return len(msg.WaveData) > 0 })
	transcriptions := transcriber.Transcribe(ctx, audioInput)
	userRequests := wakewordFilter.FilterByWakeWord(transcriptions)
	userRequestsConverted := chat.ToAudioMessageStreamWithoutAudioData(userRequests)
	userRequestsConverted = mergeChannels(userRequestsConverted, textInput, signals)
	completionRequests, feedbackMessages := requester.AddUserRequestsToConversation(ctx, userRequestsConverted, conversation)
	responses, err := chatCompleter.Run(ctx, completionRequests, conversation)
	if err != nil {
		cancel()
		readAll(responses)
		readAll(feedbackMessages)
		return nil, nil, err
	}

	speeches := speechGen.GenerateAudio(ctx, responses, conversation)
	resultEvents := assistantEvents(speeches)
	events := mergeChannels(feedbackMessages, resultEvents)

	return events, conversation, nil
}

// ttsLangModels converts the configured language-to-voice-model mapping for the
// TTS client.
func ttsLangModels(models map[string]config.TTSVoiceModel) map[string]tts.VoiceModel {
	if len(models) == 0 {
		return nil
	}
	langModels := make(map[string]tts.VoiceModel, len(models))
	for lang, voiceModel := range models {
		langModels[lang] = tts.VoiceModel{Model: voiceModel.Model, Voice: voiceModel.Voice}
	}
	return langModels
}

func assistantEvents(msgs <-chan AudioMessage) <-chan Event {
	ch := make(chan Event)

	go func() {
		defer close(ch)

		for msg := range msgs {
			ch <- Event{
				Role:         model.RoleAssistant,
				AudioMessage: msg,
			}
		}
	}()

	return ch
}

func readAll[T any](ch <-chan T) {
	for range ch {
	}
}
