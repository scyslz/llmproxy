// Portions of this file are derived from QuantumNous/new-api
// (https://github.com/QuantumNous/new-api) relaykit relayconvert
// (claude_messages/to_oai_chat_req.go), AGPL-3.0.
// Copyright (C) QuantumNous. Ported and adapted for llmproxy, 2026.

package convert

import (
	"fmt"
	"strings"
)

// ClaudeMessagesRequestToOpenAIChat 把 Claude Messages 请求转写为
// OpenAI Chat Completions 请求。
func ClaudeMessagesRequestToOpenAIChat(claudeRequest *ClaudeRequest) (*GeneralOpenAIRequest, error) {
	if claudeRequest == nil {
		return nil, fmt.Errorf("claude request is nil")
	}
	openAIRequest := &GeneralOpenAIRequest{
		Model:       claudeRequest.Model,
		Temperature: claudeRequest.Temperature,
	}
	if claudeRequest.MaxTokens != nil {
		openAIRequest.MaxTokens = getPointer(*claudeRequest.MaxTokens)
	}
	if claudeRequest.TopP != nil {
		openAIRequest.TopP = getPointer(*claudeRequest.TopP)
	}
	if claudeRequest.TopK != nil {
		openAIRequest.TopK = getPointer(*claudeRequest.TopK)
	}
	if claudeRequest.Stream != nil {
		openAIRequest.Stream = getPointer(*claudeRequest.Stream)
	}
	if len(claudeRequest.StopSequences) == 1 {
		openAIRequest.Stop = claudeRequest.StopSequences[0]
	} else if len(claudeRequest.StopSequences) > 1 {
		openAIRequest.Stop = claudeRequest.StopSequences
	}

	// thinking -> reasoning_effort（按 budget_tokens 粗略映射）。
	if claudeRequest.Thinking != nil && claudeRequest.Thinking.Type == "enabled" && claudeRequest.Thinking.BudgetTokens != nil {
		openAIRequest.ReasoningEffort = reasoningEffortFromBudget(*claudeRequest.Thinking.BudgetTokens)
	}

	openAITools := make([]ToolCallRequest, 0)
	for _, claudeTool := range claudeRequest.ParseTools() {
		openAITools = append(openAITools, ToolCallRequest{
			Type: "function",
			Function: FunctionRequest{
				Name:        claudeTool.Name,
				Description: claudeTool.Description,
				Parameters:  jsonRawOrObject(claudeTool.InputSchema),
			},
		})
	}
	if len(openAITools) > 0 {
		openAIRequest.Tools = openAITools
	}
	if choice := claudeToolChoiceToOpenAI(claudeRequest.ToolChoice); choice != nil {
		openAIRequest.ToolChoice = choice
	}

	openAIMessages := make([]Message, 0)
	if claudeRequest.System != nil {
		if claudeRequest.IsStringSystem() && claudeRequest.GetStringSystem() != "" {
			var msg Message
			msg.Role = "system"
			msg.SetStringContent(claudeRequest.GetStringSystem())
			openAIMessages = append(openAIMessages, msg)
		} else {
			systems := claudeRequest.ParseSystem()
			if len(systems) > 0 {
				var b strings.Builder
				for _, system := range systems {
					if system.Type == ContentTypeText {
						b.WriteString(system.GetText())
					}
				}
				var msg Message
				msg.Role = "system"
				msg.SetStringContent(b.String())
				openAIMessages = append(openAIMessages, msg)
			}
		}
	}

	type unnamedToolResult struct {
		index int
		id    string
	}
	toolNames := make(map[string]string)
	var unnamedToolResults []unnamedToolResult

	for _, claudeMessage := range claudeRequest.Messages {
		openAIMessage := Message{Role: claudeMessage.Role}
		if openAIMessage.Role == "" {
			openAIMessage.Role = "user"
		}
		if claudeMessage.IsStringContent() {
			openAIMessage.SetStringContent(claudeMessage.GetStringContent())
			openAIMessages = append(openAIMessages, openAIMessage)
			continue
		}
		content, err := claudeMessage.ParseContent()
		if err != nil {
			return nil, err
		}
		var toolCalls []ToolCallRequest
		mediaMessages := make([]MediaContent, 0, len(content))

		for _, block := range content {
			if block.Id != "" {
				if _, exists := toolNames[block.Id]; !exists {
					toolNames[block.Id] = block.Name
				}
			}
			switch block.Type {
			case ContentTypeText, "input_text":
				mediaMessages = append(mediaMessages, MediaContent{
					Type:         ContentTypeText,
					Text:         block.GetText(),
					CacheControl: block.CacheControl,
				})
			case "image":
				url := claudeImageSourceURL(block.Source)
				if url == "" {
					continue
				}
				mediaMessages = append(mediaMessages, MediaContent{
					Type:     ContentTypeImageURL,
					ImageUrl: &MessageImageUrl{Url: url},
				})
			case "document":
				if block.Source == nil {
					continue
				}
				if block.Source.Type == "text" {
					mediaMessages = append(mediaMessages, MediaContent{Type: ContentTypeText, Text: interface2String(block.Source.Data)})
					continue
				}
				if block.Source.Type != "base64" || block.Source.MediaType != "application/pdf" {
					continue
				}
				mediaMessages = append(mediaMessages, MediaContent{
					Type: ContentTypeFile,
					File: &MessageFile{
						FileName: "document.pdf",
						FileData: "data:application/pdf;base64," + interface2String(block.Source.Data),
					},
				})
			case "tool_use":
				toolCalls = append(toolCalls, ToolCallRequest{
					ID:   block.Id,
					Type: "function",
					Function: FunctionRequest{
						Name:      block.Name,
						Arguments: mustJSONString(block.Input),
					},
				})
			case "tool_result":
				toolName := block.Name
				if toolName == "" {
					unnamedToolResults = append(unnamedToolResults, unnamedToolResult{index: len(openAIMessages), id: block.ToolUseId})
				}
				toolMsg := Message{
					Role:       "tool",
					Name:       &toolName,
					ToolCallId: block.ToolUseId,
				}
				if block.IsStringContent() {
					toolMsg.SetStringContent(block.GetStringContent())
				} else {
					text, media := claudeToolResultToChat(block.ParseMediaContent())
					toolMsg.SetStringContent(text)
					mediaMessages = append(mediaMessages, media...)
				}
				openAIMessages = append(openAIMessages, toolMsg)
			}
		}

		if len(toolCalls) > 0 {
			openAIMessage.SetToolCalls(toolCalls)
		}
		if len(mediaMessages) > 0 {
			openAIMessage.SetMediaContent(mediaMessages)
		}
		if len(openAIMessage.ParseContent()) > 0 || len(openAIMessage.ToolCalls) > 0 {
			openAIMessages = append(openAIMessages, openAIMessage)
		}
	}
	for _, result := range unnamedToolResults {
		if result.index < len(openAIMessages) && openAIMessages[result.index].Name != nil {
			*openAIMessages[result.index].Name = toolNames[result.id]
		}
	}

	openAIRequest.Messages = openAIMessages
	return openAIRequest, nil
}

// SetMediaContent 将媒体块写入 Message.Content（保留 OpenAI 数组形态）。
func (m *Message) SetMediaContent(contents []MediaContent) {
	m.Content = contents
	m.parsedContent = contents
}

func jsonRawOrObject(raw []byte) any {
	var out any
	if err := unmarshalJSON(raw, &out); err != nil {
		return map[string]any{"type": "object", "properties": map[string]any{}}
	}
	return out
}

func claudeToolChoiceToOpenAI(choice any) any {
	if choice == nil {
		return nil
	}
	b, err := marshalJSON(choice)
	if err != nil {
		return nil
	}
	var c ClaudeToolChoice
	if err := unmarshalJSON(b, &c); err != nil {
		return nil
	}
	switch c.Type {
	case "auto":
		return "auto"
	case "any":
		return "required"
	case "tool":
		if c.Name == "" {
			return nil
		}
		return map[string]any{"type": "function", "function": map[string]any{"name": c.Name}}
	case "none":
		return "none"
	default:
		return nil
	}
}

func reasoningEffortFromBudget(budget int) string {
	switch {
	case budget <= 0:
		return ""
	case budget < 2048:
		return "low"
	case budget < 8192:
		return "medium"
	default:
		return "high"
	}
}
