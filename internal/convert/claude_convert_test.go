// Portions of this file are derived from QuantumNous/new-api relayconvert tests
// (AGPL-3.0, Copyright QuantumNous). Ported and adapted for llmproxy, 2026.

package convert

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestChatRequestToClaudeMessages(t *testing.T) {
	req := &GeneralOpenAIRequest{
		Model:     "claude-3-5-sonnet",
		MaxTokens: toPtr[uint](1024),
		Messages: []Message{
			{Role: "system", Content: "You are helpful."},
			{Role: "user", Content: "weather?"},
			{Role: "assistant", ToolCalls: mustJSON(t, []ToolCallRequest{{
				ID: "call_1", Type: "function",
				Function: FunctionRequest{Name: "get_weather", Arguments: `{"city":"Shanghai"}`},
			}})},
			{Role: "tool", ToolCallId: "call_1", Content: "sunny"},
		},
		Tools: []ToolCallRequest{{
			Type:     "function",
			Function: FunctionRequest{Name: "get_weather", Parameters: map[string]any{"type": "object", "properties": map[string]any{}}},
		}},
	}
	out, err := OpenAIChatRequestToClaudeMessages(req)
	if err != nil {
		t.Fatalf("convert: %v", err)
	}
	if out.Model != "claude-3-5-sonnet" || out.MaxTokens == nil || *out.MaxTokens != 1024 {
		t.Fatalf("model/max_tokens wrong: %+v", out)
	}
	if out.System == nil || len(out.ParseSystem()) == 0 {
		t.Fatalf("system message lost")
	}
	if len(out.ParseTools()) != 1 || out.ParseTools()[0].Name != "get_weather" {
		t.Fatalf("tools lost: %+v", out.Tools)
	}
	if len(out.Messages) < 3 {
		t.Fatalf("messages lost: %d", len(out.Messages))
	}
	// assistant tool_calls must become tool_use, tool message must become tool_result.
	var sawToolUse, sawToolResult bool
	for _, m := range out.Messages {
		blocks, _ := m.ParseContent()
		for _, b := range blocks {
			switch b.Type {
			case "tool_use":
				sawToolUse = true
				if b.Name != "get_weather" {
					t.Errorf("tool_use name wrong: %+v", b)
				}
			case "tool_result":
				sawToolResult = true
				if b.ToolUseId != "call_1" {
					t.Errorf("tool_result id wrong: %+v", b)
				}
			}
		}
	}
	if !sawToolUse || !sawToolResult {
		t.Fatalf("tool blocks missing: use=%v result=%v", sawToolUse, sawToolResult)
	}
}

func TestClaudeRequestToChatMessages(t *testing.T) {
	req := &ClaudeRequest{
		Model:     "claude-3-5-sonnet",
		MaxTokens: toPtr[uint](2048),
		System:    "be nice",
		Messages: []ClaudeMessage{{
			Role: "user",
			Content: []any{
				map[string]any{"type": "text", "text": "hello"},
				map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": "aGk="}},
			},
		}},
		Tools: []ClaudeTool{{Name: "get_weather", InputSchema: json.RawMessage(`{"type":"object"}`)}},
	}
	out, err := ClaudeMessagesRequestToOpenAIChat(req)
	if err != nil {
		t.Fatalf("convert: %v", err)
	}
	if out.Model != "claude-3-5-sonnet" || out.MaxTokens == nil || *out.MaxTokens != 2048 {
		t.Fatalf("model/max_tokens wrong: %+v", out)
	}
	if len(out.Tools) != 1 || out.Tools[0].Function.Name != "get_weather" {
		t.Fatalf("tools lost: %+v", out.Tools)
	}
	if len(out.Messages) < 2 || out.Messages[0].Role != "system" {
		t.Fatalf("messages wrong: %+v", out.Messages)
	}
	parts := out.Messages[1].ParseContent()
	if len(parts) != 2 || parts[1].Type != ContentTypeImageURL {
		t.Fatalf("image part not converted: %+v", parts)
	}
}

func TestChatResponseToClaudeResponse(t *testing.T) {
	resp := &OpenAITextResponse{
		Id:    "chatcmpl-1",
		Model: "gpt-4o",
		Choices: []OpenAITextResponseChoice{{
			Index:        0,
			FinishReason: "tool_calls",
			Message: Message{
				Role:    "assistant",
				Content: "thinking about it",
				ToolCalls: mustJSON(t, []ToolCallResponse{{
					ID: "call_1", Type: "function",
					Function: FunctionResponse{Name: "get_weather", Arguments: `{"city":"Shanghai"}`},
				}}),
			},
		}},
		Usage: Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15,
			PromptTokensDetails: InputTokenDetails{CachedTokens: 4}},
	}
	out := ResponseChat2Claude(resp)
	if out == nil || out.StopReason != "tool_use" {
		t.Fatalf("response wrong: %+v", out)
	}
	var text, toolUse bool
	for _, block := range out.Content {
		switch block.Type {
		case "text":
			text = true
		case "tool_use":
			toolUse = true
			if block.Id != "call_1" || block.Name != "get_weather" {
				t.Errorf("tool_use wrong: %+v", block)
			}
			input, _ := block.Input.(map[string]any)
			if input["city"] != "Shanghai" {
				t.Errorf("tool input wrong: %+v", block.Input)
			}
		}
	}
	if !text || !toolUse {
		t.Fatalf("content blocks missing: text=%v tool=%v", text, toolUse)
	}
	if out.Usage == nil || out.Usage.InputTokens != 6 || out.Usage.CacheReadInputTokens != 4 || out.Usage.OutputTokens != 5 {
		t.Fatalf("usage wrong: %+v", out.Usage)
	}
}

func TestClaudeResponseToChatResponse(t *testing.T) {
	usage := &ClaudeUsage{InputTokens: 6, CacheReadInputTokens: 4, OutputTokens: 5}
	resp := &ClaudeResponse{
		Id:         "msg_1",
		Type:       "message",
		Model:      "claude-3-5-sonnet",
		StopReason: "end_turn",
		Usage:      usage,
		Content: []ClaudeMediaMessage{
			{Type: "text", Text: toPtr("hello")},
		},
	}
	out := ResponseClaude2OpenAI(resp)
	if out.Id != "msg_1" || out.Choices[0].FinishReason != "stop" {
		t.Fatalf("chat response wrong: %+v", out)
	}
	if !strings.Contains(out.Choices[0].Message.StringContent(), "hello") {
		t.Fatalf("text lost: %+v", out.Choices[0].Message)
	}
	if out.Usage.PromptTokens != 10 || out.Usage.PromptTokensDetails.CachedTokens != 4 {
		t.Fatalf("usage wrong: %+v", out.Usage)
	}
}

func TestChatStreamToClaudeEvents(t *testing.T) {
	state := NewChatToClaudeStreamState("claude-3-5-sonnet")
	mk := func(content string, finish string) *ChatCompletionsStreamResponse {
		choice := ChatCompletionsStreamResponseChoice{
			Index: 0,
			Delta: ChatCompletionsStreamResponseChoiceDelta{Content: toPtr(content)},
		}
		if finish != "" {
			choice.FinishReason = &finish
		}
		return &ChatCompletionsStreamResponse{Id: "chatcmpl-1", Model: "gpt-4o", Choices: []ChatCompletionsStreamResponseChoice{choice}}
	}
	var events []*ClaudeResponse
	events = append(events, state.ConvertChunk(mk("Hel", ""))...)
	events = append(events, state.ConvertChunk(mk("lo", "stop"))...)
	events = append(events, state.Finalize()...)

	if len(events) < 6 {
		t.Fatalf("too few events: %d", len(events))
	}
	var types []string
	for _, ev := range events {
		types = append(types, ev.Type)
	}
	if types[0] != "message_start" {
		t.Fatalf("stream must start with message_start: %v", types)
	}
	if types[len(types)-1] != "message_stop" || types[len(types)-2] != "message_delta" {
		t.Fatalf("stream must end with message_delta/message_stop: %v", types)
	}
	joined := strings.Join(types, ",")
	for _, want := range []string{"content_block_start", "content_block_delta", "content_block_stop"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %s in %v", want, types)
		}
	}
	// the terminal message_delta must carry stop_reason and usage.
	last := events[len(events)-2]
	if last.Delta == nil || last.Delta.StopReason == nil || *last.Delta.StopReason != "end_turn" {
		t.Fatalf("stop reason wrong: %+v", last)
	}
	if last.Usage == nil {
		t.Fatalf("usage missing")
	}
}

func TestClaudeStreamToChatChunks(t *testing.T) {
	state := NewClaudeToChatStreamState()
	mk := func(ev ClaudeResponse) *ClaudeResponse { return &ev }
	var chunks []ChatCompletionsStreamResponse
	idx := 0
	for _, ev := range []*ClaudeResponse{
		mk(ClaudeResponse{Type: "message_start", Message: &ClaudeMediaMessage{Id: "msg_1", Model: "claude", Usage: &ClaudeUsage{InputTokens: 3}}}),
		mk(ClaudeResponse{Type: "content_block_start", Index: &idx, ContentBlock: &ClaudeMediaMessage{Type: "text", Text: toPtr("")}}),
		mk(ClaudeResponse{Type: "content_block_delta", Index: &idx, Delta: &ClaudeMediaMessage{Type: "text_delta", Text: toPtr("Hi")}}),
		mk(ClaudeResponse{Type: "content_block_stop", Index: &idx}),
		mk(ClaudeResponse{Type: "message_delta", Delta: &ClaudeMediaMessage{StopReason: toPtr("end_turn")}, Usage: &ClaudeUsage{InputTokens: 3, OutputTokens: 1}}),
		mk(ClaudeResponse{Type: "message_stop"}),
	} {
		chunk, err := state.ConvertChunk(ev)
		if err != nil {
			t.Fatalf("convert %s: %v", ev.Type, err)
		}
		if chunk != nil {
			chunks = append(chunks, *chunk)
		}
	}
	chunks = append(chunks, state.Finalize()...)
	var text strings.Builder
	var finish string
	for _, ch := range chunks {
		for _, choice := range ch.Choices {
			if choice.Delta.Content != nil {
				text.WriteString(*choice.Delta.Content)
			}
			if choice.FinishReason != nil {
				finish = *choice.FinishReason
			}
		}
	}
	if text.String() != "Hi" || finish != "stop" {
		t.Fatalf("stream wrong: text=%q finish=%q", text.String(), finish)
	}
	if state.Usage == nil || state.Usage.TotalTokens != 4 {
		t.Fatalf("usage wrong: %+v", state.Usage)
	}
}

func TestResponsesRequestToClaudeMessages(t *testing.T) {
	req := &OpenAIResponsesRequest{
		Model:        "gpt-4o",
		Instructions: json.RawMessage(`"be concise"`),
		Input:        json.RawMessage(`[{"role":"user","content":[{"type":"input_text","text":"hi"}]}]`),
	}
	out, err := ResponsesRequestToClaudeMessages(req)
	if err != nil {
		t.Fatalf("convert: %v", err)
	}
	if out.Model != "gpt-4o" || len(out.Messages) == 0 {
		t.Fatalf("converted request wrong: %+v", out)
	}
	if out.MaxTokens == nil {
		t.Fatalf("claude requires max_tokens")
	}
}

func TestClaudeResponseToResponsesResponse(t *testing.T) {
	resp := &ClaudeResponse{
		Id:         "msg_1",
		Type:       "message",
		Model:      "claude-3-5-sonnet",
		StopReason: "end_turn",
		Usage:      &ClaudeUsage{InputTokens: 3, OutputTokens: 2},
		Content:    []ClaudeMediaMessage{{Type: "text", Text: toPtr("hello")}},
	}
	out, usage, err := ClaudeResponseToResponsesResponse(resp)
	if err != nil {
		t.Fatalf("convert: %v", err)
	}
	if out == nil || out.Model != "claude-3-5-sonnet" {
		t.Fatalf("responses response wrong: %+v", out)
	}
	var text string
	for _, item := range out.Output {
		for _, part := range item.Content {
			text += part.Text
		}
	}
	if text != "hello" {
		t.Fatalf("text wrong: %q", text)
	}
	if usage == nil || usage.TotalTokens != 5 {
		t.Fatalf("usage wrong: %+v", usage)
	}
}
