// Portions of this file are derived from QuantumNous/new-api
// (https://github.com/QuantumNous/new-api) relaykit relayconvert
// (oai_chat/to_claude_messages_req.go), AGPL-3.0.
// Copyright (C) QuantumNous. Ported and adapted for llmproxy, 2026.

package convert

import (
	"fmt"
	"strings"
)

const defaultClaudeMaxTokens = 8192

// OpenAIChatRequestToClaudeMessages 把 OpenAI Chat Completions 请求转写为
// Claude Messages 请求。
func OpenAIChatRequestToClaudeMessages(textRequest *GeneralOpenAIRequest) (*ClaudeRequest, error) {
	if textRequest == nil {
		return nil, fmt.Errorf("chat request is nil")
	}
	claudeRequest := &ClaudeRequest{
		Model:       textRequest.Model,
		Temperature: textRequest.Temperature,
	}
	if textRequest.TopP != nil {
		claudeRequest.TopP = getPointer(*textRequest.TopP)
	}
	if textRequest.TopK != nil {
		claudeRequest.TopK = getPointer(*textRequest.TopK)
	}
	if textRequest.MaxCompletionTokens != nil && *textRequest.MaxCompletionTokens > 0 {
		claudeRequest.MaxTokens = getPointer(*textRequest.MaxCompletionTokens)
	} else if textRequest.MaxTokens != nil && *textRequest.MaxTokens > 0 {
		claudeRequest.MaxTokens = getPointer(*textRequest.MaxTokens)
	}
	if claudeRequest.MaxTokens == nil {
		claudeRequest.MaxTokens = getPointer[uint](defaultClaudeMaxTokens)
	}
	if textRequest.Stream != nil && *textRequest.Stream {
		claudeRequest.Stream = getPointer(true)
	}
	if textRequest.ReasoningEffort != "" {
		budget := budgetFromEffort(textRequest.ReasoningEffort)
		claudeRequest.Thinking = &ClaudeThinking{Type: "enabled", BudgetTokens: getPointer(budget)}
		// Anthropic 要求 thinking 与 temperature 不同时出现，且 budget 小于
		// max_tokens。
		claudeRequest.Temperature = nil
		if claudeRequest.MaxTokens == nil || int(*claudeRequest.MaxTokens) <= budget {
			claudeRequest.MaxTokens = getPointer[uint](uint(budget + 1024))
		}
	}
	claudeRequest.StopSequences = parseClaudeStopSequences(textRequest.Stop)

	claudeTools := make([]ClaudeTool, 0, len(textRequest.Tools))
	for _, tool := range textRequest.Tools {
		if tool.Function.Name == "" {
			continue
		}
		schema, err := FunctionParametersToInputSchema(tool.Function.Parameters)
		if err != nil {
			continue
		}
		claudeTools = append(claudeTools, ClaudeTool{
			Name:        tool.Function.Name,
			Description: tool.Function.Description,
			InputSchema: schema,
		})
	}
	if len(claudeTools) > 0 {
		claudeRequest.Tools = claudeTools
	}
	if choice := MapOpenAIToolChoice(textRequest.ToolChoice, textRequest.ParallelTooCalls); choice != nil {
		claudeRequest.ToolChoice = choice
	}

	formatMessages := normalizeChatMessages(textRequest.Messages)
	claudeMessages := make([]ClaudeMessage, 0)
	var systemMessages []ClaudeMediaMessage
	placeholderUserMessage := ClaudeMessage{
		Role: "user",
		Content: []ClaudeMediaMessage{
			{Type: "text", Text: getPointer("...")},
		},
	}
	isFirstMessage := true

	for _, message := range formatMessages {
		if message.Role == "system" {
			if message.IsStringContent() {
				if text := message.StringContent(); text != "" {
					systemMessages = append(systemMessages, ClaudeMediaMessage{Type: "text", Text: getPointer(text)})
				}
			} else {
				for _, part := range message.ParseContent() {
					if part.Type == ContentTypeText && part.Text != "" {
						systemMessages = append(systemMessages, ClaudeMediaMessage{Type: "text", Text: getPointer(part.Text)})
					}
				}
			}
			continue
		}

		if isFirstMessage {
			isFirstMessage = false
			if message.Role != "user" {
				claudeMessages = append(claudeMessages, placeholderUserMessage)
			}
		}

		claudeMessage := ClaudeMessage{Role: message.Role}
		if message.Role == "tool" {
			result := ClaudeMediaMessage{
				Type:      "tool_result",
				ToolUseId: message.ToolCallId,
				Content:   message.Content,
			}
			if len(claudeMessages) > 0 && claudeMessages[len(claudeMessages)-1].Role == "user" {
				last := &claudeMessages[len(claudeMessages)-1]
				blocks := claudeContentBlocks(last.Content)
				blocks = append(blocks, result)
				last.Content = blocks
				continue
			}
			claudeMessage.Role = "user"
			claudeMessage.Content = []ClaudeMediaMessage{result}
		} else if message.IsStringContent() && message.ToolCalls == nil {
			text := message.StringContent()
			if text == "" {
				text = "..."
			}
			claudeMessage.Content = text
		} else {
			blocks := make([]ClaudeMediaMessage, 0)
			for _, part := range message.ParseContent() {
				switch part.Type {
				case ContentTypeText:
					if part.Text != "" {
						blocks = append(blocks, ClaudeMediaMessage{Type: "text", Text: getPointer(part.Text)})
					}
				default:
					if block, ok := claudeBlockFromMedia(part); ok {
						blocks = append(blocks, *block)
					}
				}
			}
			if message.ToolCalls != nil {
				for _, toolCall := range message.ParseToolCalls() {
					input := any(map[string]any{})
					if strings.TrimSpace(toolCall.Function.Arguments) != "" {
						if err := unmarshalJSON([]byte(toolCall.Function.Arguments), &input); err != nil {
							input = map[string]any{}
						}
					}
					blocks = append(blocks, ClaudeMediaMessage{
						Type:  "tool_use",
						Id:    toolCall.ID,
						Name:  toolCall.Function.Name,
						Input: input,
					})
				}
			}
			if len(blocks) == 0 {
				blocks = append(blocks, ClaudeMediaMessage{Type: "text", Text: getPointer("...")})
			}
			claudeMessage.Content = blocks
		}
		claudeMessages = append(claudeMessages, claudeMessage)
	}
	if len(claudeMessages) == 0 && len(systemMessages) > 0 {
		claudeMessages = append(claudeMessages, placeholderUserMessage)
	}

	if len(systemMessages) > 0 {
		claudeRequest.System = systemMessages
	}
	claudeRequest.Messages = claudeMessages
	return claudeRequest, nil
}

// normalizeChatMessages 合并相邻同角色消息并补齐空内容占位，避免 Claude
// 因空 content / 相邻同角色消息拒绝请求。
func normalizeChatMessages(messages []Message) []Message {
	formatMessages := make([]Message, 0, len(messages))
	lastMessage := Message{Role: "tool"}
	lastMessageHasPlaceholder := false
	for _, message := range messages {
		switch message.Role {
		case "":
			message.Role = "user"
		case "developer":
			message.Role = "system"
		case "function":
			if message.ToolCallId != "" {
				message.Role = "tool"
			} else {
				message.Role = "user"
			}
		case "tool":
			if message.ToolCallId == "" {
				message.Role = "user"
			}
		case "system", "user", "assistant":
		default:
			message.Role = "user"
		}
		fmtMessage := Message{Role: message.Role, Content: message.Content}
		if message.Role == "tool" {
			fmtMessage.ToolCallId = message.ToolCallId
		}
		if message.Role == "assistant" && message.ToolCalls != nil {
			fmtMessage.ToolCalls = message.ToolCalls
		}
		if lastMessage.Role == message.Role && lastMessage.Role != "tool" {
			if lastMessage.IsStringContent() && message.IsStringContent() {
				previousToolCalls := lastMessage.ParseToolCalls()
				currentToolCalls := fmtMessage.ParseToolCalls()
				if len(previousToolCalls) > 0 || len(currentToolCalls) > 0 {
					texts := make([]string, 0, 2)
					isToolPlaceholder := lastMessageHasPlaceholder && len(previousToolCalls) > 0
					if previousText := lastMessage.StringContent(); previousText != "" && !isToolPlaceholder {
						texts = append(texts, previousText)
					}
					if currentText := message.StringContent(); currentText != "" {
						texts = append(texts, currentText)
					}
					fmtMessage.SetStringContent(strings.Join(texts, " "))
					fmtMessage.SetToolCalls(append(previousToolCalls, currentToolCalls...))
				} else {
					fmtMessage.SetStringContent(fmt.Sprintf("%s %s", lastMessage.StringContent(), message.StringContent()))
				}
				formatMessages = formatMessages[:len(formatMessages)-1]
			}
		}
		hasPlaceholder := fmtMessage.Content == nil || (fmtMessage.IsStringContent() && fmtMessage.StringContent() == "")
		if hasPlaceholder {
			fmtMessage.SetStringContent("...")
		}
		formatMessages = append(formatMessages, fmtMessage)
		lastMessage = fmtMessage
		lastMessageHasPlaceholder = hasPlaceholder
	}
	return formatMessages
}

func claudeContentBlocks(content any) []ClaudeMediaMessage {
	switch v := content.(type) {
	case []ClaudeMediaMessage:
		return v
	case string:
		return []ClaudeMediaMessage{{Type: "text", Text: getPointer(v)}}
	default:
		return nil
	}
}

// budgetFromEffort 把 OpenAI reasoning_effort 粗略映射为 Claude thinking 预算。
func budgetFromEffort(effort string) int {
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "low", "minimal":
		return 1024
	case "medium":
		return 4096
	case "high":
		return 8192
	default:
		return 4096
	}
}
