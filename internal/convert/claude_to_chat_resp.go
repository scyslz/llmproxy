// Portions of this file are derived from QuantumNous/new-api
// (https://github.com/QuantumNous/new-api) relaykit relayconvert
// (claude_messages/to_oai_chat_resp.go), AGPL-3.0.
// Copyright (C) QuantumNous. Ported and adapted for llmproxy, 2026.

package convert

import (
	"fmt"
	"strings"
)

// ClaudeToChatStreamState 把 Claude content block 索引映射到 Chat
// tool_calls 的独立连续索引，避免文本/thinking 块造成空洞。
type ClaudeToChatStreamState struct {
	toolIndexByContentBlock map[int]int
	blockTypeByContentBlock map[int]string
	nextToolIndex           int
	Usage                   *Usage
	ResponseID              string
	Model                   string
	FinishReason            string
	Done                    bool
}

func NewClaudeToChatStreamState() *ClaudeToChatStreamState {
	return &ClaudeToChatStreamState{
		toolIndexByContentBlock: make(map[int]int),
		blockTypeByContentBlock: make(map[int]string),
		Usage:                   &Usage{},
	}
}

// ConvertChunk 把一个 Claude 流式事件转写为一个 Chat chunk（可能为 nil）。
func (s *ClaudeToChatStreamState) ConvertChunk(claudeResponse *ClaudeResponse) (*ChatCompletionsStreamResponse, error) {
	if s == nil {
		return nil, fmt.Errorf("Claude-to-Chat stream state is required")
	}
	if claudeResponse == nil {
		return nil, nil
	}
	if s.toolIndexByContentBlock == nil {
		s.toolIndexByContentBlock = make(map[int]int)
	}
	if s.blockTypeByContentBlock == nil {
		s.blockTypeByContentBlock = make(map[int]string)
	}

	converted := *claudeResponse
	switch claudeResponse.Type {
	case "message_start":
		if claudeResponse.Message != nil {
			s.ResponseID = claudeResponse.Message.Id
			s.Model = claudeResponse.Message.Model
			if claudeResponse.Message.Usage != nil {
				s.Usage = UsageFromClaudeUsage(claudeResponse.Message.Usage)
			}
		}
	case "content_block_start":
		if claudeResponse.ContentBlock == nil {
			break
		}
		blockType := strings.TrimSpace(claudeResponse.ContentBlock.Type)
		if blockType == "" {
			break
		}
		if claudeResponse.Index == nil {
			return nil, fmt.Errorf("Claude content block stream start is missing index")
		}
		contentBlockIndex := *claudeResponse.Index
		s.blockTypeByContentBlock[contentBlockIndex] = blockType
		if blockType != "tool_use" {
			if isClaudeHostedToolStreamBlock(blockType) {
				return nil, nil
			}
			break
		}
		toolIndex, exists := s.toolIndexByContentBlock[contentBlockIndex]
		if !exists {
			toolIndex = s.nextToolIndex
			s.nextToolIndex++
			s.toolIndexByContentBlock[contentBlockIndex] = toolIndex
		}
		converted.Index = getPointer(toolIndex)
	case "content_block_delta":
		if claudeResponse.Delta != nil && claudeResponse.Delta.Usage != nil {
			// 非标准字段，忽略。
		}
		if claudeResponse.Delta == nil || claudeResponse.Delta.Type != "input_json_delta" {
			break
		}
		if claudeResponse.Index == nil {
			return nil, fmt.Errorf("Claude tool-use stream delta is missing content block index")
		}
		if claudeResponse.Delta.PartialJson == nil {
			return nil, fmt.Errorf("Claude tool-use stream delta is missing partial JSON")
		}
		contentBlockIndex := *claudeResponse.Index
		toolIndex, exists := s.toolIndexByContentBlock[contentBlockIndex]
		if !exists {
			if isClaudeHostedToolStreamBlock(s.blockTypeByContentBlock[contentBlockIndex]) {
				return nil, nil
			}
			return nil, fmt.Errorf("Claude tool-use stream delta references unknown content block index %d", contentBlockIndex)
		}
		converted.Index = getPointer(toolIndex)
	case "content_block_stop":
		if claudeResponse.Index != nil {
			delete(s.blockTypeByContentBlock, *claudeResponse.Index)
		}
	case "message_delta":
		if claudeResponse.Usage != nil {
			s.Usage = UsageFromClaudeUsage(claudeResponse.Usage)
		}
		if claudeResponse.Delta != nil && claudeResponse.Delta.StopReason != nil {
			s.FinishReason = *claudeResponse.Delta.StopReason
		}
	case "message_stop":
		s.Done = true
		return nil, nil
	}

	chunk := StreamResponseClaude2OpenAI(&converted)
	if chunk == nil {
		return nil, nil
	}
	if s.ResponseID != "" {
		chunk.Id = s.ResponseID
	}
	if s.Model != "" {
		chunk.Model = s.Model
	}
	return chunk, nil
}

// Finalize 在上游未发送 message_stop 时补一个终止 chunk。
func (s *ClaudeToChatStreamState) Finalize() []ChatCompletionsStreamResponse {
	if s == nil || s.Done {
		return nil
	}
	s.Done = true
	finish := ClaudeStopReasonToOpenAIFinishReason(s.FinishReason)
	if finish == "" {
		finish = "stop"
	}
	chunk := ChatCompletionsStreamResponse{
		Id:      s.ResponseID,
		Object:  "chat.completion.chunk",
		Created: nowUnix(),
		Model:   s.Model,
		Choices: []ChatCompletionsStreamResponseChoice{{
			Delta:        ChatCompletionsStreamResponseChoiceDelta{},
			FinishReason: &finish,
			Index:        0,
		}},
	}
	if s.Usage != nil {
		chunk.Usage = s.Usage
	}
	return []ChatCompletionsStreamResponse{chunk}
}

func isClaudeHostedToolStreamBlock(blockType string) bool {
	switch blockType {
	case "server_tool_use", "mcp_tool_use", "web_search_tool_result", "mcp_tool_result",
		"code_execution_tool_result", "web_fetch_tool_result":
		return true
	default:
		return false
	}
}

// StreamResponseClaude2OpenAI 把单个 Claude 流式事件转为 Chat chunk。
func StreamResponseClaude2OpenAI(claudeResponse *ClaudeResponse) *ChatCompletionsStreamResponse {
	if claudeResponse == nil {
		return nil
	}
	var response ChatCompletionsStreamResponse
	response.Object = "chat.completion.chunk"
	response.Model = claudeResponse.Model
	response.Choices = make([]ChatCompletionsStreamResponseChoice, 0)
	tools := make([]ToolCallResponse, 0)
	fcIdx := claudeResponse.GetIndex()
	var choice ChatCompletionsStreamResponseChoice

	switch claudeResponse.Type {
	case "message_start":
		if claudeResponse.Message != nil {
			response.Id = claudeResponse.Message.Id
			response.Model = claudeResponse.Message.Model
			response.Usage = UsageFromClaudeUsage(claudeResponse.Message.Usage)
		}
		choice.Delta.SetContentString("")
		choice.Delta.Role = "assistant"
	case "content_block_start":
		if claudeResponse.ContentBlock == nil {
			return nil
		}
		if claudeResponse.ContentBlock.Type == "text" && claudeResponse.ContentBlock.Text != nil {
			choice.Delta.SetContentString(*claudeResponse.ContentBlock.Text)
		}
		if claudeResponse.ContentBlock.Type == "tool_use" {
			tools = append(tools, ToolCallResponse{
				Index: getPointer(fcIdx),
				ID:    claudeResponse.ContentBlock.Id,
				Type:  "function",
				Function: FunctionResponse{
					Name:      claudeResponse.ContentBlock.Name,
					Arguments: "",
				},
			})
		}
	case "content_block_delta":
		if claudeResponse.Delta == nil {
			return nil
		}
		choice.Delta.Content = claudeResponse.Delta.Text
		switch claudeResponse.Delta.Type {
		case "input_json_delta":
			if claudeResponse.Delta.PartialJson != nil {
				tools = append(tools, ToolCallResponse{
					Type:  "function",
					Index: getPointer(fcIdx),
					Function: FunctionResponse{
						Arguments: *claudeResponse.Delta.PartialJson,
					},
				})
			}
		case "signature_delta":
			signature := "\n"
			choice.Delta.ReasoningContent = &signature
		case "thinking_delta":
			choice.Delta.ReasoningContent = claudeResponse.Delta.Thinking
		case "text_delta":
			choice.Delta.Content = claudeResponse.Delta.Text
		}
	case "message_delta":
		if claudeResponse.Delta != nil && claudeResponse.Delta.StopReason != nil {
			finishReason := ClaudeStopReasonToOpenAIFinishReason(*claudeResponse.Delta.StopReason)
			if finishReason != "" {
				choice.FinishReason = &finishReason
			}
		}
		if claudeResponse.Usage != nil {
			response.Usage = UsageFromClaudeUsage(claudeResponse.Usage)
		}
	case "message_stop", "ping":
		return nil
	default:
		return nil
	}
	if len(tools) > 0 {
		choice.Delta.Content = nil
		choice.Delta.ToolCalls = tools
	}
	response.Choices = append(response.Choices, choice)
	return &response
}

// ResponseClaude2OpenAI 把 Claude 非流式响应转为 OpenAI Chat 响应。
func ResponseClaude2OpenAI(claudeResponse *ClaudeResponse) *OpenAITextResponse {
	choices := make([]OpenAITextResponseChoice, 0)
	fullTextResponse := OpenAITextResponse{
		Id:      elseString(claudeResponse.Id, "chatcmpl-"+shortID()),
		Object:  "chat.completion",
		Created: nowUnix(),
		Model:   claudeResponse.Model,
		Usage:   toUsageValue(UsageFromClaudeUsage(claudeResponse.Usage)),
	}
	var responseText strings.Builder
	var thinkingContent string
	tools := make([]ToolCallResponse, 0)

	for _, message := range claudeResponse.Content {
		switch message.Type {
		case "tool_use":
			args, _ := marshalJSON(message.Input)
			tools = append(tools, ToolCallResponse{
				ID:   message.Id,
				Type: "function",
				Function: FunctionResponse{
					Name:      message.Name,
					Arguments: string(args),
				},
			})
		case "thinking":
			if message.Thinking != nil {
				thinkingContent = *message.Thinking
			}
		case "text":
			responseText.WriteString(message.GetText())
		}
	}

	choice := OpenAITextResponseChoice{
		Index:        0,
		Message:      Message{Role: "assistant"},
		FinishReason: ClaudeStopReasonToOpenAIFinishReason(claudeResponse.StopReason),
	}
	choice.Message.SetStringContent(responseText.String())
	if thinkingContent != "" {
		choice.Message.ReasoningContent = &thinkingContent
	}
	if len(tools) > 0 {
		choice.Message.SetToolCalls(tools)
	}
	fullTextResponse.Choices = append(choices, choice)
	return &fullTextResponse
}
