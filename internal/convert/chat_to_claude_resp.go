// Portions of this file are derived from QuantumNous/new-api
// (https://github.com/QuantumNous/new-api) relaykit relayconvert
// (oai_chat/to_claude_messages_resp.go), AGPL-3.0.
// Copyright (C) QuantumNous. Ported and adapted for llmproxy, 2026.

package convert

import (
	"strings"
)

const (
	claudeBlockTypeNone     = "none"
	claudeBlockTypeText     = "text"
	claudeBlockTypeTools    = "tools"
	claudeBlockTypeThinking = "thinking"
)

type claudeStreamToolCall struct {
	BlockIndex       int
	ID               string
	Name             string
	PendingArguments string
	Started          bool
}

// ChatToClaudeStreamState 累积 OpenAI Chat 流式 chunk 并输出 Claude SSE 事件。
type ChatToClaudeStreamState struct {
	LastMessagesType  string
	Index             int
	Usage             *Usage
	FinishReason      string
	Done              bool
	ResponseID        string
	Model             string
	Created           int64
	SendResponseCount int

	ToolCallBaseIndex      int
	ToolCallMaxIndexOffset int
	ToolCalls              []*claudeStreamToolCall
	ToolCallByIndex        map[int]*claudeStreamToolCall
	ToolCallByID           map[string]*claudeStreamToolCall
}

func NewChatToClaudeStreamState(model string) *ChatToClaudeStreamState {
	return &ChatToClaudeStreamState{
		LastMessagesType: claudeBlockTypeNone,
		Model:            model,
		Created:          nowUnix(),
		Usage:            &Usage{},
		ToolCallByIndex:  make(map[int]*claudeStreamToolCall),
		ToolCallByID:     make(map[string]*claudeStreamToolCall),
	}
}

func (s *ChatToClaudeStreamState) sendCountInc() {
	s.SendResponseCount++
}

func (s *ChatToClaudeStreamState) stopOpenBlocks() []*ClaudeResponse {
	switch s.LastMessagesType {
	case claudeBlockTypeText, claudeBlockTypeThinking:
		return []*ClaudeResponse{{Type: "content_block_stop", Index: getPointer(s.Index)}}
	case claudeBlockTypeTools:
		out := make([]*ClaudeResponse, 0)
		for _, tool := range s.ToolCalls {
			if tool != nil && tool.Started {
				out = append(out, &ClaudeResponse{Type: "content_block_stop", Index: getPointer(tool.BlockIndex)})
			}
		}
		return out
	default:
		return nil
	}
}

func (s *ChatToClaudeStreamState) startPendingToolBlocks() []*ClaudeResponse {
	if s.LastMessagesType != claudeBlockTypeTools {
		return nil
	}
	out := make([]*ClaudeResponse, 0)
	for _, tool := range s.ToolCalls {
		if tool == nil || tool.Started || tool.Name == "" {
			continue
		}
		if tool.ID == "" {
			tool.ID = "toolu_" + shortID()
		}
		idx := tool.BlockIndex
		out = append(out, &ClaudeResponse{
			Index: &idx,
			Type:  "content_block_start",
			ContentBlock: &ClaudeMediaMessage{
				Id:    tool.ID,
				Type:  "tool_use",
				Name:  tool.Name,
				Input: map[string]any{},
			},
		})
		tool.Started = true
		if tool.PendingArguments != "" {
			args := tool.PendingArguments
			out = append(out, &ClaudeResponse{
				Index: &idx,
				Type:  "content_block_delta",
				Delta: &ClaudeMediaMessage{Type: "input_json_delta", PartialJson: &args},
			})
			tool.PendingArguments = ""
		}
	}
	return out
}

func (s *ChatToClaudeStreamState) appendStopOpenBlocks(out []*ClaudeResponse) []*ClaudeResponse {
	out = append(out, s.startPendingToolBlocks()...)
	out = append(out, s.stopOpenBlocks()...)
	return out
}

func (s *ChatToClaudeStreamState) stopAndAdvance() {
	if s.LastMessagesType == claudeBlockTypeNone {
		return
	}
	if s.LastMessagesType == claudeBlockTypeTools {
		s.Index = s.ToolCallBaseIndex + len(s.ToolCalls)
		s.ToolCallBaseIndex = 0
		s.ToolCallMaxIndexOffset = 0
		s.ToolCalls = nil
		s.ToolCallByIndex = make(map[int]*claudeStreamToolCall)
		s.ToolCallByID = make(map[string]*claudeStreamToolCall)
	} else {
		s.Index++
	}
	s.LastMessagesType = claudeBlockTypeNone
}

// ConvertChunk 把一个 Chat 流式 chunk 转为若干 Claude 事件。
func (s *ChatToClaudeStreamState) ConvertChunk(chunk *ChatCompletionsStreamResponse) []*ClaudeResponse {
	if s == nil || chunk == nil || s.Done {
		return nil
	}
	s.sendCountInc()
	var out []*ClaudeResponse

	if chunk.Id != "" {
		s.ResponseID = chunk.Id
	}
	if chunk.Model != "" && s.Model == "" {
		s.Model = chunk.Model
	}
	if chunk.Usage != nil {
		s.Usage = UsageFromChatUsage(chunk.Usage)
	}

	if s.SendResponseCount == 1 {
		startUsage := ClaudeUsageFromUsage(&Usage{})
		msg := &ClaudeMediaMessage{
			Id:    s.ResponseID,
			Model: s.Model,
			Type:  "message",
			Role:  "assistant",
			Usage: startUsage,
		}
		msg.Content = []any{}
		out = append(out, &ClaudeResponse{Type: "message_start", Message: msg})
	}

	if len(chunk.Choices) == 0 {
		// usage-only chunk
		if chunk.Usage != nil {
			out = append(out, s.appendStopOpenBlocks(nil)...)
			stop := OpenAIStopReasonToClaude(s.FinishReason)
			if stop == "" {
				stop = "end_turn"
			}
			out = append(out,
				&ClaudeResponse{
					Type:  "message_delta",
					Usage: ClaudeUsageFromUsage(s.Usage),
					Delta: &ClaudeMediaMessage{StopReason: &stop},
				},
				&ClaudeResponse{Type: "message_stop"},
			)
			s.Done = true
		}
		return out
	}

	choice := chunk.Choices[0]
	doneChunk := choice.FinishReason != nil && *choice.FinishReason != ""
	if doneChunk {
		s.FinishReason = *choice.FinishReason
	}

	if len(choice.Delta.ToolCalls) > 0 {
		if s.LastMessagesType != claudeBlockTypeTools {
			out = append(out, s.appendStopOpenBlocks(nil)...)
			s.stopAndAdvance()
			s.ToolCallBaseIndex = s.Index
			s.ToolCallMaxIndexOffset = 0
			s.ToolCalls = nil
			s.ToolCallByIndex = make(map[int]*claudeStreamToolCall)
			s.ToolCallByID = make(map[string]*claudeStreamToolCall)
		}
		s.LastMessagesType = claudeBlockTypeTools
		for i, toolCall := range choice.Delta.ToolCalls {
			toolIndex := i
			if toolCall.Index != nil {
				toolIndex = *toolCall.Index
			}
			incomingID := strings.TrimSpace(toolCall.ID)
			var tool *claudeStreamToolCall
			if incomingID != "" {
				tool = s.ToolCallByID[incomingID]
			}
			if tool == nil {
				tool = s.ToolCallByIndex[toolIndex]
			}
			if tool != nil && incomingID != "" && tool.ID != "" && tool.ID != incomingID {
				tool = nil
			}
			if tool == nil {
				tool = &claudeStreamToolCall{BlockIndex: s.ToolCallBaseIndex + len(s.ToolCalls)}
				s.ToolCalls = append(s.ToolCalls, tool)
			}
			s.ToolCallByIndex[toolIndex] = tool
			if tool.ID == "" && incomingID != "" {
				tool.ID = incomingID
				s.ToolCallByID[incomingID] = tool
			}
			if tool.Name == "" && strings.TrimSpace(toolCall.Function.Name) != "" {
				tool.Name = strings.TrimSpace(toolCall.Function.Name)
			}
			if !tool.Started {
				tool.PendingArguments += toolCall.Function.Arguments
			}

			idx := tool.BlockIndex
			if !tool.Started && tool.ID != "" && tool.Name != "" {
				out = append(out, &ClaudeResponse{
					Index: &idx,
					Type:  "content_block_start",
					ContentBlock: &ClaudeMediaMessage{
						Id:    tool.ID,
						Type:  "tool_use",
						Name:  tool.Name,
						Input: map[string]any{},
					},
				})
				tool.Started = true
				if tool.PendingArguments != "" {
					args := tool.PendingArguments
					out = append(out, &ClaudeResponse{
						Index: &idx,
						Type:  "content_block_delta",
						Delta: &ClaudeMediaMessage{Type: "input_json_delta", PartialJson: &args},
					})
					tool.PendingArguments = ""
				}
				continue
			}
			if tool.Started && toolCall.Function.Arguments != "" {
				args := toolCall.Function.Arguments
				out = append(out, &ClaudeResponse{
					Index: &idx,
					Type:  "content_block_delta",
					Delta: &ClaudeMediaMessage{Type: "input_json_delta", PartialJson: &args},
				})
			}
		}
		s.ToolCallMaxIndexOffset = len(s.ToolCalls) - 1
		if len(s.ToolCalls) > 0 {
			s.Index = s.ToolCallBaseIndex + len(s.ToolCalls) - 1
		}
	} else {
		reasoning := choice.Delta.GetReasoningContent()
		textContent := choice.Delta.GetContentString()
		if reasoning != "" {
			if s.LastMessagesType != claudeBlockTypeThinking {
				s.stopAndAdvance()
				idx := s.Index
				out = append(out, &ClaudeResponse{
					Index:        &idx,
					Type:         "content_block_start",
					ContentBlock: &ClaudeMediaMessage{Type: "thinking", Thinking: getPointer("")},
				})
			}
			s.LastMessagesType = claudeBlockTypeThinking
			out = append(out, &ClaudeResponse{
				Index: getPointer(s.Index),
				Type:  "content_block_delta",
				Delta: &ClaudeMediaMessage{Type: "thinking_delta", Thinking: &reasoning},
			})
		}
		if textContent != "" {
			if s.LastMessagesType != claudeBlockTypeText {
				s.stopAndAdvance()
				idx := s.Index
				out = append(out, &ClaudeResponse{
					Index:        &idx,
					Type:         "content_block_start",
					ContentBlock: &ClaudeMediaMessage{Type: "text", Text: getPointer("")},
				})
			}
			s.LastMessagesType = claudeBlockTypeText
			out = append(out, &ClaudeResponse{
				Index: getPointer(s.Index),
				Type:  "content_block_delta",
				Delta: &ClaudeMediaMessage{Type: "text_delta", Text: &textContent},
			})
		}
	}

	if doneChunk {
		stop := OpenAIStopReasonToClaude(s.FinishReason)
		out = append(out, s.appendStopOpenBlocks(nil)...)
		if stop == "" {
			stop = "end_turn"
		}
		out = append(out,
			&ClaudeResponse{
				Type:  "message_delta",
				Usage: ClaudeUsageFromUsage(s.Usage),
				Delta: &ClaudeMediaMessage{StopReason: &stop},
			},
			&ClaudeResponse{Type: "message_stop"},
		)
		s.Done = true
	}
	return out
}

// Finalize 在上游未发送 finish_reason 时补齐终止事件。
func (s *ChatToClaudeStreamState) Finalize() []*ClaudeResponse {
	if s == nil || s.Done {
		return nil
	}
	stop := OpenAIStopReasonToClaude(s.FinishReason)
	if stop == "" {
		stop = "end_turn"
	}
	out := s.startPendingToolBlocks()
	out = append(out, s.stopOpenBlocks()...)
	out = append(out,
		&ClaudeResponse{
			Type:  "message_delta",
			Usage: ClaudeUsageFromUsage(s.Usage),
			Delta: &ClaudeMediaMessage{StopReason: &stop},
		},
		&ClaudeResponse{Type: "message_stop"},
	)
	s.Done = true
	return out
}

// ResponseChat2Claude 把 Chat 非流式响应转为 Claude 响应。
func ResponseChat2Claude(resp *OpenAITextResponse) *ClaudeResponse {
	if resp == nil {
		return nil
	}
	var stopReason string
	contents := make([]ClaudeMediaMessage, 0)
	claudeResponse := &ClaudeResponse{
		Id:    elseString(resp.Id, "msg_"+shortID()),
		Type:  "message",
		Role:  "assistant",
		Model: resp.Model,
	}
	for _, choice := range resp.Choices {
		stopReason = OpenAIStopReasonToClaude(choice.FinishReason)
		reasoningContent := choice.Message.GetReasoningContent()
		textContent := choice.Message.StringContent()
		toolCalls := choice.Message.ParseToolCalls()
		if reasoningContent != "" {
			contents = append(contents, ClaudeMediaMessage{Type: "thinking", Thinking: &reasoningContent})
		}
		if textContent != "" || (reasoningContent == "" && len(toolCalls) == 0) {
			text := textContent
			contents = append(contents, ClaudeMediaMessage{Type: "text", Text: &text})
		}
		for _, toolUse := range toolCalls {
			var input any = map[string]any{}
			if strings.TrimSpace(toolUse.Function.Arguments) != "" {
				var parsed any
				if err := unmarshalJSON([]byte(toolUse.Function.Arguments), &parsed); err == nil && parsed != nil {
					input = parsed
				}
			}
			contents = append(contents, ClaudeMediaMessage{
				Type:  "tool_use",
				Id:    toolUse.ID,
				Name:  toolUse.Function.Name,
				Input: input,
			})
		}
	}
	claudeResponse.Content = contents
	claudeResponse.StopReason = stopReason
	claudeResponse.Usage = ClaudeUsageFromUsage(UsageFromChatUsage(&resp.Usage))
	return claudeResponse
}
