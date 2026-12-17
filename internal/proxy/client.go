package proxy

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"llmproxy/internal/domain"
)

// Provider 是转发目标上游的实例化配置快照（随配置变更重建）。
type Provider struct {
	ID                string
	Name              string
	BaseURL           string
	APIKey            string
	Models            []domain.Model
	ChatEndpoint      string
	ResponsesEndpoint string
	MessagesEndpoint  string
	DefaultModel      string
	Protocol          string
	Timeout           time.Duration
	Concurrency       int
}

// ModelByID 返回指定模型的元数据，未配置时返回 nil。
func (p *Provider) ModelByID(id string) *domain.Model {
	for i := range p.Models {
		if p.Models[i].ID == id {
			return &p.Models[i]
		}
	}
	return nil
}

// HasModel 报告该 provider 是否声明了指定模型。
func (p *Provider) HasModel(id string) bool { return p.ModelByID(id) != nil }

// ModelIDs 按 fallback 顺序返回模型 id 列表。
func (p *Provider) ModelIDs() []string {
	out := make([]string, 0, len(p.Models))
	for _, m := range p.Models {
		out = append(out, m.ID)
	}
	return out
}

// DefaultModelID 返回 defaultModel，缺省为首个模型。
func (p *Provider) DefaultModelID() string {
	if p.DefaultModel != "" {
		return p.DefaultModel
	}
	if len(p.Models) > 0 {
		return p.Models[0].ID
	}
	return ""
}

// Client 执行对上游的具体 HTTP 请求。
type Client struct {
	httpClient *http.Client
}

// NewClient 构造上游转发客户端。
func NewClient() *Client {
	return &Client{httpClient: &http.Client{Transport: &http.Transport{
		MaxIdleConns:        100,
		MaxIdleConnsPerHost: 16,
		IdleConnTimeout:     90 * time.Second,
	}}}
}

// cancelOnClose 在 Body 读完或关闭时才取消超时 context，避免响应头返回后立刻
// cancel 导致大 body（如 OpenRouter /v1/models）读到一半被切断。
type cancelOnClose struct {
	io.ReadCloser
	cancel context.CancelFunc
	once   sync.Once
}

func (c *cancelOnClose) Read(p []byte) (int, error) {
	n, err := c.ReadCloser.Read(p)
	if err != nil {
		c.once.Do(c.cancel)
	}
	return n, err
}

func (c *cancelOnClose) Close() error {
	err := c.ReadCloser.Close()
	c.once.Do(c.cancel)
	return err
}

// Do 将请求发送到上游，返回响应（调用方负责关闭 Body）。
// timeout>0 时超时覆盖到 Body 读完/关闭为止；ctx 取消（客户端断开）则返回 ctx 的错误。
func (c *Client) Do(ctx context.Context, method, url string, headers http.Header, body io.Reader, timeout time.Duration) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return nil, err
	}
	req.Header = headers
	if timeout <= 0 {
		return c.httpClient.Do(req)
	}
	dctx, cancel := context.WithTimeout(ctx, timeout)
	req = req.WithContext(dctx)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		cancel()
		return nil, err
	}
	resp.Body = &cancelOnClose{ReadCloser: resp.Body, cancel: cancel}
	return resp, nil
}

// UsageParser 增量解析 SSE 流中的 model 与 usage 字段。
type UsageParser struct {
	buf   string
	Model string
	Usage *Usage
	// HasContent becomes true once a non-empty text delta has been seen,
	// which is what the proxy uses to measure time-to-first-token.
	HasContent bool
}

// Usage 是 OpenAI 风格的 token 统计。
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	CachedTokens     int `json:"cached_tokens"`
}

// Push 喂入一段文本，兼容 chat 与 responses 两种 usage 形态及流式嵌套结构。
func (p *UsageParser) Push(text string) {
	p.buf += text
	for {
		idx := strings.IndexByte(p.buf, '\n')
		if idx < 0 {
			return
		}
		line := strings.TrimSpace(p.buf[:idx])
		p.buf = p.buf[idx+1:]
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(line[5:])
		if data == "" || data == "[DONE]" {
			continue
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal([]byte(data), &raw); err != nil {
			continue
		}
		// 部分网关把终态事件套成 {"Type":"response.completed","Payload":{...}}，
		// 这里解包后再取 model/usage，否则用量会一直记为 0。
		if payload, ok := raw["Payload"]; ok {
			var inner map[string]json.RawMessage
			if json.Unmarshal(payload, &inner) == nil && len(inner) > 0 {
				raw = inner
			}
		}
		if !p.HasContent && hasTextDelta(raw) {
			p.HasContent = true
		}
		if v, ok := raw["model"]; ok {
			var m string
			if json.Unmarshal(v, &m) == nil && m != "" {
				p.Model = m
			}
		}
		var usageRaw json.RawMessage
		if v, ok := raw["usage"]; ok {
			usageRaw = v
		} else if v, ok := raw["response"]; ok {
			var resp struct {
				Model string          `json:"model"`
				Usage json.RawMessage `json:"usage"`
			}
			if json.Unmarshal(v, &resp) == nil {
				if resp.Model != "" && p.Model == "" {
					p.Model = resp.Model
				}
				if len(resp.Usage) > 0 {
					usageRaw = resp.Usage
				}
			}
		}
		if len(usageRaw) == 0 {
			continue
		}
		var u struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
			CachedTokens     int `json:"cached_tokens"`
			Details          *struct {
				CachedTokens int `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
			CacheHitTokens int `json:"prompt_cache_hit_tokens"`
			InputTokens    int `json:"input_tokens"`
			OutputTokens   int `json:"output_tokens"`
			InputDetails   *struct {
				CachedTokens int `json:"cached_tokens"`
			} `json:"input_tokens_details"`
		}
		if err := json.Unmarshal(usageRaw, &u); err != nil {
			continue
		}
		pt := u.PromptTokens
		ct := u.CompletionTokens
		cached := 0
		// 优先取明细里非零的值：部分网关会在 prompt_tokens_details 里
		// 固定填 0，真正的命中数在 input_tokens_details 里。
		switch {
		case u.Details != nil && u.Details.CachedTokens > 0:
			cached = u.Details.CachedTokens
		case u.InputDetails != nil && u.InputDetails.CachedTokens > 0:
			cached = u.InputDetails.CachedTokens
		case u.CacheHitTokens > 0:
			cached = u.CacheHitTokens
		case u.CachedTokens > 0:
			cached = u.CachedTokens
		}
		if pt == 0 && u.InputTokens > 0 {
			pt = u.InputTokens
		}
		if ct == 0 && u.OutputTokens > 0 {
			ct = u.OutputTokens
		}
		if pt != 0 || ct != 0 || cached != 0 {
			p.Usage = &Usage{PromptTokens: pt, CompletionTokens: ct, CachedTokens: cached}
		}
	}
}

// hasTextDelta reports whether a single SSE data frame carries a non-empty
// text/reasoning delta (Chat, Responses or Claude Messages shapes).
func hasTextDelta(raw map[string]json.RawMessage) bool {
	// Chat Completions: choices[].delta.content / reasoning_content, choices[].text
	if v, ok := raw["choices"]; ok {
		var choices []struct {
			Delta struct {
				Content          json.RawMessage `json:"content"`
				ReasoningContent json.RawMessage `json:"reasoning_content"`
				Reasoning        json.RawMessage `json:"reasoning"`
				Text             json.RawMessage `json:"text"`
			} `json:"delta"`
			Text json.RawMessage `json:"text"`
		}
		if json.Unmarshal(v, &choices) == nil {
			for _, c := range choices {
				if hasNonEmptyText(c.Delta.Content) || hasNonEmptyText(c.Delta.ReasoningContent) ||
					hasNonEmptyText(c.Delta.Reasoning) || hasNonEmptyText(c.Delta.Text) ||
					hasNonEmptyText(c.Text) {
					return true
				}
			}
		}
	}
	// Responses API: delta (string) / text
	if v, ok := raw["delta"]; ok {
		if hasNonEmptyText(v) {
			return true
		}
		// Claude Messages: delta.text / delta.thinking
		var d struct {
			Text     json.RawMessage `json:"text"`
			Thinking json.RawMessage `json:"thinking"`
		}
		if json.Unmarshal(v, &d) == nil && (hasNonEmptyText(d.Text) || hasNonEmptyText(d.Thinking)) {
			return true
		}
	}
	if v, ok := raw["text"]; ok && hasNonEmptyText(v) {
		return true
	}
	return false
}

// hasNonEmptyText accepts either a string or an array of text parts (multimodal
// delta) and reports whether any of them carries non-empty text.
func hasNonEmptyText(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s != ""
	}
	var parts []struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) == nil {
		for _, p := range parts {
			if p.Text != "" {
				return true
			}
		}
	}
	return false
}

// ResolveTargetURL 构建上游目标 URL，行为对齐 Node 版本：
//   - 配置了 openaiEndpoint 时直接使用（拼在 baseUrl 后）
//   - 否则在 baseUrl 后附加 /v1 + 去掉 /v1 前缀的请求子路径
func ResolveTargetURL(baseURL, chatEndpoint, requestPath string) string {
	base := strings.TrimRight(baseURL, "/")
	configured := strings.TrimSpace(chatEndpoint)
	if configured != "" {
		if !strings.HasPrefix(configured, "/") {
			configured = "/" + configured
		}
		return base + configured
	}
	endpointBase := base
	for _, s := range []string{"/v1", "/openai", "/v1beta", "/api", "/v4", "/v2", "/v3"} {
		if strings.HasSuffix(base, s) {
			endpointBase = base
			goto haveBase
		}
	}
	endpointBase = base + "/v1"
haveBase:
	sub := requestPath
	if idx := strings.Index(requestPath, "/v1"); idx >= 0 {
		sub = requestPath[idx+3:]
	}
	if !strings.HasPrefix(sub, "/") {
		sub = "/" + sub
	}
	return endpointBase + sub
}

// ShortID 生成 16 位十六进制请求标识。
func ShortID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
