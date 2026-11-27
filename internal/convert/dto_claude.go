// Anthropic Claude Messages API 数据结构子集。
//
// Derived from QuantumNous/new-api
// (https://github.com/QuantumNous/new-api) relaykit/dto, licensed under
// AGPL-3.0. Copyright (C) QuantumNous. Adapted for llmproxy's stdlib-only
// architecture; fields not needed by the gateway are omitted.

package convert

import "encoding/json"

// ClaudeMessageSource 是 Claude 图片/文档内容块的 source 字段。
type ClaudeMessageSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type,omitempty"`
	Data      any    `json:"data,omitempty"`
	Url       string `json:"url,omitempty"`
}

// ClaudeMediaMessage 同时表示请求内容块与流式响应内容块/增量。
type ClaudeMediaMessage struct {
	Type         string               `json:"type,omitempty"`
	Text         *string              `json:"text,omitempty"`
	Thinking     *string              `json:"thinking,omitempty"`
	Signature    string               `json:"signature,omitempty"`
	Model        string               `json:"model,omitempty"`
	Source       *ClaudeMessageSource `json:"source,omitempty"`
	Usage        *ClaudeUsage         `json:"usage,omitempty"`
	StopReason   *string              `json:"stop_reason,omitempty"`
	PartialJson  *string              `json:"partial_json,omitempty"`
	Role         string               `json:"role,omitempty"`
	Id           string               `json:"id,omitempty"`
	Name         string               `json:"name,omitempty"`
	Input        any                  `json:"input,omitempty"`
	Content      any                  `json:"content,omitempty"`
	ToolUseId    string               `json:"tool_use_id,omitempty"`
	IsError      *bool                `json:"is_error,omitempty"`
	CacheControl json.RawMessage      `json:"cache_control,omitempty"`
	Citations    json.RawMessage      `json:"citations,omitempty"`
	Citation     json.RawMessage      `json:"citation,omitempty"`
}

func (c *ClaudeMediaMessage) SetText(s string) {
	c.Text = &s
}

func (c *ClaudeMediaMessage) GetText() string {
	if c == nil || c.Text == nil {
		return ""
	}
	return *c.Text
}

func (c *ClaudeMediaMessage) IsStringContent() bool {
	if c == nil || c.Content == nil {
		return false
	}
	_, ok := c.Content.(string)
	return ok
}

func (c *ClaudeMediaMessage) GetStringContent() string {
	if c == nil || c.Content == nil {
		return ""
	}
	switch v := c.Content.(type) {
	case string:
		return v
	case []any:
		var out string
		for _, item := range v {
			m, ok := item.(map[string]any)
			if !ok || m["type"] != ContentTypeText {
				continue
			}
			if text, ok := m["text"].(string); ok {
				out += text
			}
		}
		return out
	}
	return ""
}

// ParseMediaContent 把 tool_result 的数组内容解析成内容块列表。
func (c *ClaudeMediaMessage) ParseMediaContent() []ClaudeMediaMessage {
	var out []ClaudeMediaMessage
	if c == nil || c.Content == nil {
		return out
	}
	b, err := marshalJSON(c.Content)
	if err != nil {
		return out
	}
	_ = unmarshalJSON(b, &out)
	return out
}

// ClaudeMessage 是 Claude 请求中的一条消息。
type ClaudeMessage struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

func (c *ClaudeMessage) IsStringContent() bool {
	if c.Content == nil {
		return false
	}
	_, ok := c.Content.(string)
	return ok
}

func (c *ClaudeMessage) GetStringContent() string {
	if c == nil || c.Content == nil {
		return ""
	}
	switch v := c.Content.(type) {
	case string:
		return v
	case []any:
		var out string
		for _, item := range v {
			m, ok := item.(map[string]any)
			if !ok || m["type"] != ContentTypeText {
				continue
			}
			if text, ok := m["text"].(string); ok {
				out += text
			}
		}
		return out
	}
	return ""
}

func (c *ClaudeMessage) ParseContent() ([]ClaudeMediaMessage, error) {
	var out []ClaudeMediaMessage
	if c == nil || c.Content == nil {
		return out, nil
	}
	b, err := marshalJSON(c.Content)
	if err != nil {
		return nil, err
	}
	if err := unmarshalJSON(b, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// ClaudeTool 是 Claude Messages API 的函数工具定义。
type ClaudeTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema"`
}

type ClaudeToolChoice struct {
	Type                   string `json:"type"`
	Name                   string `json:"name,omitempty"`
	DisableParallelToolUse bool   `json:"disable_parallel_tool_use,omitempty"`
}

// ClaudeRequest 是 POST /v1/messages 请求体。
type ClaudeRequest struct {
	Model         string          `json:"model"`
	System        any             `json:"system,omitempty"`
	Messages      []ClaudeMessage `json:"messages,omitempty"`
	MaxTokens     *uint           `json:"max_tokens,omitempty"`
	StopSequences []string        `json:"stop_sequences,omitempty"`
	Temperature   *float64        `json:"temperature,omitempty"`
	TopP          *float64        `json:"top_p,omitempty"`
	TopK          *int            `json:"top_k,omitempty"`
	Stream        *bool           `json:"stream,omitempty"`
	Tools         any             `json:"tools,omitempty"`
	ToolChoice    any             `json:"tool_choice,omitempty"`
	Thinking      *ClaudeThinking `json:"thinking,omitempty"`
	Metadata      json.RawMessage `json:"metadata,omitempty"`
	CacheControl  json.RawMessage `json:"cache_control,omitempty"`
}

type ClaudeThinking struct {
	Type         string `json:"type,omitempty"`
	BudgetTokens *int   `json:"budget_tokens,omitempty"`
}

func (c *ClaudeRequest) IsStringSystem() bool {
	_, ok := c.System.(string)
	return ok
}

func (c *ClaudeRequest) GetStringSystem() string {
	if s, ok := c.System.(string); ok {
		return s
	}
	return ""
}

func (c *ClaudeRequest) ParseSystem() []ClaudeMediaMessage {
	var out []ClaudeMediaMessage
	if c == nil || c.System == nil {
		return out
	}
	b, err := marshalJSON(c.System)
	if err != nil {
		return out
	}
	_ = unmarshalJSON(b, &out)
	return out
}

// ParseTools 返回 Claude 工具定义列表（忽略 server tool 等未知类型）。
func (c *ClaudeRequest) ParseTools() []ClaudeTool {
	var out []ClaudeTool
	if c == nil || c.Tools == nil {
		return out
	}
	b, err := marshalJSON(c.Tools)
	if err != nil {
		return out
	}
	_ = unmarshalJSON(b, &out)
	return out
}

// ClaudeUsage 是 Claude Messages API 的 usage 字段。
type ClaudeUsage struct {
	InputTokens              int                       `json:"input_tokens"`
	CacheCreationInputTokens int                       `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int                       `json:"cache_read_input_tokens"`
	OutputTokens             int                       `json:"output_tokens"`
	CacheCreation            *ClaudeCacheCreationUsage `json:"cache_creation,omitempty"`
}

type ClaudeCacheCreationUsage struct {
	Ephemeral5mInputTokens int `json:"ephemeral_5m_input_tokens,omitempty"`
	Ephemeral1hInputTokens int `json:"ephemeral_1h_input_tokens,omitempty"`
}

func (u *ClaudeUsage) GetCacheCreation5mTokens() int {
	if u == nil || u.CacheCreation == nil {
		return 0
	}
	return u.CacheCreation.Ephemeral5mInputTokens
}

func (u *ClaudeUsage) GetCacheCreation1hTokens() int {
	if u == nil || u.CacheCreation == nil {
		return 0
	}
	return u.CacheCreation.Ephemeral1hInputTokens
}

func (u *ClaudeUsage) GetCacheCreationTotalTokens() int {
	if u == nil {
		return 0
	}
	if u.CacheCreationInputTokens > 0 {
		return u.CacheCreationInputTokens
	}
	return u.GetCacheCreation5mTokens() + u.GetCacheCreation1hTokens()
}

// ClaudeResponse 同时覆盖非流式响应与流式事件（event type 在 Type 字段）。
type ClaudeResponse struct {
	Id           string               `json:"id,omitempty"`
	Type         string               `json:"type"`
	Role         string               `json:"role,omitempty"`
	Content      []ClaudeMediaMessage `json:"content,omitempty"`
	StopReason   string               `json:"stop_reason,omitempty"`
	Model        string               `json:"model,omitempty"`
	Error        any                  `json:"error,omitempty"`
	Usage        *ClaudeUsage         `json:"usage,omitempty"`
	Index        *int                 `json:"index,omitempty"`
	ContentBlock *ClaudeMediaMessage  `json:"content_block,omitempty"`
	Delta        *ClaudeMediaMessage  `json:"delta,omitempty"`
	Message      *ClaudeMediaMessage  `json:"message,omitempty"`
}

func (c *ClaudeResponse) GetIndex() int {
	if c == nil || c.Index == nil {
		return 0
	}
	return *c.Index
}
