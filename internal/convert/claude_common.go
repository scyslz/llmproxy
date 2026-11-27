// Portions of this file are derived from QuantumNous/new-api
// (https://github.com/QuantumNous/new-api), AGPL-3.0.
// Copyright (C) QuantumNous. Ported and adapted for llmproxy, 2026.

package convert

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ClaudeStopReasonToOpenAIFinishReason 将 Claude 的 stop_reason 映射为
// OpenAI Chat Completions 的 finish_reason。
func ClaudeStopReasonToOpenAIFinishReason(reason string) string {
	switch reason {
	case "end_turn", "stop_sequence":
		return "stop"
	case "max_tokens":
		return "length"
	case "tool_use":
		return "tool_calls"
	case "refusal":
		return "content_filter"
	default:
		return reason
	}
}

// OpenAIStopReasonToClaude 将 OpenAI finish_reason 映射为 Claude stop_reason。
func OpenAIStopReasonToClaude(reason string) string {
	switch reason {
	case "stop":
		return "end_turn"
	case "length":
		return "max_tokens"
	case "tool_calls", "function_call":
		return "tool_use"
	case "content_filter":
		return "refusal"
	default:
		return reason
	}
}

// UsageFromClaudeUsage 把 Claude usage 归一化为内部 Usage：
// PromptTokens 采用总输入（输入 + 缓存命中 + 缓存写入），CachedTokens 记录
// 缓存命中，便于日志与计费沿用现有逻辑。
func UsageFromClaudeUsage(u *ClaudeUsage) *Usage {
	if u == nil {
		return &Usage{}
	}
	cacheWrite := u.GetCacheCreationTotalTokens()
	if cacheWrite == 0 {
		cacheWrite = u.CacheCreationInputTokens
	}
	prompt := u.InputTokens + u.CacheReadInputTokens + cacheWrite
	return &Usage{
		PromptTokens:         prompt,
		CompletionTokens:     u.OutputTokens,
		TotalTokens:          prompt + u.OutputTokens,
		InputTokens:          prompt,
		OutputTokens:         u.OutputTokens,
		PromptCacheHitTokens: u.CacheReadInputTokens,
		PromptTokensDetails: InputTokenDetails{
			CachedTokens:         u.CacheReadInputTokens,
			CachedCreationTokens: cacheWrite,
			CacheWriteTokens:     cacheWrite,
		},
	}
}

// ClaudeUsageFromUsage 把内部 Usage 映射回 Claude usage。
func ClaudeUsageFromUsage(u *Usage) *ClaudeUsage {
	if u == nil {
		return &ClaudeUsage{}
	}
	cacheRead := u.PromptTokensDetails.CachedTokens
	if u.InputTokensDetails != nil && u.InputTokensDetails.CachedTokens > cacheRead {
		cacheRead = u.InputTokensDetails.CachedTokens
	}
	if cacheRead == 0 {
		cacheRead = u.PromptCacheHitTokens
	}
	cacheWrite := u.PromptTokensDetails.CachedCreationTokens
	if cacheWrite == 0 {
		cacheWrite = u.PromptTokensDetails.CacheWriteTokens
	}
	if u.InputTokensDetails != nil {
		if u.InputTokensDetails.CachedCreationTokens > cacheWrite {
			cacheWrite = u.InputTokensDetails.CachedCreationTokens
		}
		if u.InputTokensDetails.CacheWriteTokens > cacheWrite {
			cacheWrite = u.InputTokensDetails.CacheWriteTokens
		}
	}
	input := u.PromptTokens - cacheRead - cacheWrite
	if input < 0 {
		input = 0
	}
	out := &ClaudeUsage{
		InputTokens:              input,
		CacheCreationInputTokens: cacheWrite,
		CacheReadInputTokens:     cacheRead,
		OutputTokens:             u.CompletionTokens,
	}
	if cacheWrite > 0 {
		out.CacheCreation = &ClaudeCacheCreationUsage{Ephemeral5mInputTokens: cacheWrite}
	}
	return out
}

// FunctionParametersToInputSchema 把 OpenAI function.parameters 归一化为
// Claude input_schema（确保 type/properties 存在）。
func FunctionParametersToInputSchema(params any) (json.RawMessage, error) {
	if params == nil {
		return json.RawMessage(`{"type":"object","properties":{}}`), nil
	}
	b, err := marshalJSON(params)
	if err != nil {
		return nil, err
	}
	var obj map[string]json.RawMessage
	if err := unmarshalJSON(b, &obj); err != nil || obj == nil {
		return json.RawMessage(`{"type":"object","properties":{}}`), nil
	}
	if _, ok := obj["type"]; !ok {
		obj["type"] = json.RawMessage(`"object"`)
	}
	if _, ok := obj["properties"]; !ok {
		obj["properties"] = json.RawMessage(`{}`)
	}
	return marshalJSON(obj)
}

// MapOpenAIToolChoice 把 OpenAI tool_choice 转成 Claude tool_choice。
func MapOpenAIToolChoice(toolChoice any, parallel *bool) *ClaudeToolChoice {
	choice := &ClaudeToolChoice{}
	switch v := toolChoice.(type) {
	case nil:
		return nil
	case string:
		switch v {
		case "auto":
			choice.Type = "auto"
		case "required", "any":
			choice.Type = "any"
		case "none":
			// Claude 没有显式 none；用 auto 并由调用方省略工具。
			return nil
		default:
			return nil
		}
	case map[string]any:
		typ, _ := v["type"].(string)
		switch typ {
		case "function":
			if fn, ok := v["function"].(map[string]any); ok {
				if name, ok := fn["name"].(string); ok && name != "" {
					choice.Type = "tool"
					choice.Name = name
				}
			}
		case "auto", "any", "tool":
			choice.Type = typ
			if name, ok := v["name"].(string); ok {
				choice.Name = name
			}
		}
	default:
		return nil
	}
	if choice.Type == "" {
		return nil
	}
	if parallel != nil && !*parallel {
		choice.DisableParallelToolUse = true
	}
	return choice
}

// claudeImageSourceURL 把 Claude 图片 source 转为 Chat image_url。
func claudeImageSourceURL(source *ClaudeMessageSource) string {
	if source == nil || source.Type == "file" {
		return ""
	}
	if source.Url != "" {
		return source.Url
	}
	data := interface2String(source.Data)
	if data == "" {
		return ""
	}
	mediaType := source.MediaType
	if mediaType == "" {
		mediaType = "image/png"
	}
	return fmt.Sprintf("data:%s;base64,%s", mediaType, data)
}

// claudeSourceFromDataURL 把 Chat 的 data URL 拆分回 Claude base64 source。
func claudeSourceFromDataURL(url string) *ClaudeMessageSource {
	if !strings.HasPrefix(url, "data:") {
		if strings.HasPrefix(url, "http://") || strings.HasPrefix(url, "https://") {
			return &ClaudeMessageSource{Type: "url", Url: url}
		}
		return nil
	}
	rest := strings.TrimPrefix(url, "data:")
	idx := strings.Index(rest, ";base64,")
	if idx < 0 {
		return nil
	}
	return &ClaudeMessageSource{
		Type:      "base64",
		MediaType: rest[:idx],
		Data:      rest[idx+len(";base64,"):],
	}
}

// claudeBlockFromMedia 把 Chat 媒体内容块转换为 Claude 内容块。
func claudeBlockFromMedia(media MediaContent) (*ClaudeMediaMessage, bool) {
	switch media.Type {
	case ContentTypeText, "input_text":
		text := media.Text
		return &ClaudeMediaMessage{Type: "text", Text: &text}, true
	case ContentTypeImageURL:
		var url string
		switch v := media.ImageUrl.(type) {
		case string:
			url = v
		case *MessageImageUrl:
			if v != nil {
				url = v.Url
			}
		case map[string]any:
			url, _ = v["url"].(string)
		}
		src := claudeSourceFromDataURL(url)
		if src == nil {
			return nil, false
		}
		return &ClaudeMediaMessage{Type: "image", Source: src}, true
	case ContentTypeFile:
		var file *MessageFile
		switch v := media.File.(type) {
		case *MessageFile:
			file = v
		case map[string]any:
			file = &MessageFile{}
			if s, ok := v["filename"].(string); ok {
				file.FileName = s
			}
			if s, ok := v["file_data"].(string); ok {
				file.FileData = s
			}
		}
		if file == nil || file.FileData == "" {
			return nil, false
		}
		src := claudeSourceFromDataURL(file.FileData)
		if src == nil {
			return nil, false
		}
		if src.Type == "base64" && strings.HasPrefix(src.MediaType, "application/pdf") {
			return &ClaudeMediaMessage{Type: "document", Source: src}, true
		}
		// 文本型文档退化为 text 块，避免上游拒绝未知媒体类型。
		if src.Type == "base64" {
			if data, err := base64.StdEncoding.DecodeString(src.Data.(string)); err == nil {
				text := string(data)
				return &ClaudeMediaMessage{Type: "text", Text: &text}, true
			}
		}
		return nil, false
	}
	return nil, false
}

// claudeToolResultToChat 把 tool_result 数组内容映射为 Chat 工具消息文本；
// 图片等非文本内容作为后续 user 消息的媒体块返回。
func claudeToolResultToChat(blocks []ClaudeMediaMessage) (string, []MediaContent) {
	texts := make([]string, 0, len(blocks))
	media := make([]MediaContent, 0, len(blocks))
	for _, block := range blocks {
		switch block.Type {
		case ContentTypeText, "input_text":
			if text := block.GetText(); text != "" {
				texts = append(texts, text)
			}
		case "image":
			url := claudeImageSourceURL(block.Source)
			if url == "" {
				return mustJSONString(blocks), nil
			}
			media = append(media, MediaContent{Type: ContentTypeImageURL, ImageUrl: &MessageImageUrl{Url: url}})
		default:
			return mustJSONString(blocks), nil
		}
	}
	switch {
	case len(texts) == 0 && len(media) == 0:
		return mustJSONString(blocks), nil
	case len(texts) == 0:
		return "[image]", media
	default:
		return strings.Join(texts, "\n"), media
	}
}

func mustJSONString(v any) string {
	b, err := marshalJSON(v)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func parseClaudeStopSequences(stop any) []string {
	switch v := stop.(type) {
	case string:
		return []string{v}
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

func elseString(v, fallback string) string {
	if v != "" {
		return v
	}
	return fallback
}

func toUsageValue(u *Usage) Usage {
	if u == nil {
		return Usage{}
	}
	return *u
}

func nowUnix() int64 {
	return time.Now().Unix()
}

func shortID() string {
	return strconv.FormatInt(time.Now().UnixNano(), 36)
}
