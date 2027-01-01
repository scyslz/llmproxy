package proxy

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"llmproxy/internal/convert"
	"llmproxy/internal/domain"
	"llmproxy/internal/logging"
	"llmproxy/internal/redact"
)

const (
	protoChat      = "chat"
	protoResponses = "responses"
	protoClaude    = "claude"
)

func isConvertPath(path string) bool {
	return strings.HasSuffix(path, "/chat/completions") ||
		strings.HasSuffix(path, "/responses") ||
		strings.HasSuffix(path, "/messages")
}

func buildPassthroughURL(base, origPath string) string {
	base = strings.TrimRight(base, "/")
	if strings.HasSuffix(base, "/v1") && strings.HasPrefix(origPath, "/v1/") {
		origPath = origPath[3:]
	} else if strings.HasSuffix(base, "/v1") && origPath == "/v1" {
		origPath = ""
	}
	if origPath != "" && !strings.HasPrefix(origPath, "/") {
		origPath = "/" + origPath
	}
	return base + origPath
}

// inboundProtocol 根据请求路径判断客户端使用的协议。
func inboundProtocol(path string) string {
	if strings.HasSuffix(path, "/v1/responses") || strings.HasSuffix(path, "/responses") {
		return protoResponses
	}
	if strings.HasSuffix(path, "/v1/messages") || strings.HasSuffix(path, "/messages") {
		return protoClaude
	}
	return protoChat
}

// upstreamProtocol 解析 provider 对指定模型期望的协议；known=false 表示未知（需探测）。
func (p *Provider) upstreamProtocol(model string) (proto string, known bool) {
	if m := p.ModelByID(model); m != nil && m.Protocol != "" {
		return m.Protocol, true
	}
	if p.Protocol != "" {
		return p.Protocol, true
	}
	return "", false
}

func targetSubPath(proto string) string {
	switch proto {
	case protoResponses:
		return "/responses"
	case protoClaude:
		return "/messages"
	default:
		return "/chat/completions"
	}
}

// buildTargetURL 根据协议构造上游 URL（等价于 ResolveTargetURL 但使用目标协议子路径）。
func buildTargetURL(p *Provider, proto string) string {
	base := strings.TrimRight(p.BaseURL, "/")
	var configured string
	switch proto {
	case protoResponses:
		configured = strings.TrimSpace(p.ResponsesEndpoint)
	case protoClaude:
		configured = strings.TrimSpace(p.MessagesEndpoint)
	default:
		configured = strings.TrimSpace(p.ChatEndpoint)
	}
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
	return endpointBase + targetSubPath(proto)
}

// convertRequestBody 将请求体在 inbound 协议与目标协议间转换。
func convertRequestBody(inbound, target string, body map[string]interface{}) (map[string]interface{}, error) {
	if inbound == target {
		return body, nil
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}

	// Claude 入站：先转成 Chat Completions，再按目标协议继续转换。
	if inbound == protoClaude {
		var req convert.ClaudeRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		chatReq, err := convert.ClaudeMessagesRequestToOpenAIChat(&req)
		if err != nil {
			return nil, err
		}
		if target == protoResponses {
			out, err := convert.ChatCompletionsRequestToResponsesRequest(chatReq)
			if err != nil {
				return nil, err
			}
			return marshalMap(out)
		}
		return marshalMap(chatReq)
	}

	// Claude 目标协议统一以 Chat Completions 为中转。
	if target == protoClaude {
		chatReq, err := requestBodyToChat(inbound, raw)
		if err != nil {
			return nil, err
		}
		out, err := convert.OpenAIChatRequestToClaudeMessages(chatReq)
		if err != nil {
			return nil, err
		}
		return marshalMap(out)
	}

	switch {
	case inbound == protoChat && target == protoResponses:
		var req convert.GeneralOpenAIRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		out, err := convert.ChatCompletionsRequestToResponsesRequest(&req)
		if err != nil {
			return nil, err
		}
		return marshalMap(out)
	case inbound == protoResponses && target == protoChat:
		var req convert.OpenAIResponsesRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		out, err := convert.ResponsesRequestToChatCompletionsRequest(&req)
		if err != nil {
			return nil, err
		}
		return marshalMap(out)
	}
	return body, nil
}

// requestBodyToChat 把任意入站协议请求体归一化为 Chat Completions 请求。
func requestBodyToChat(inbound string, raw []byte) (*convert.GeneralOpenAIRequest, error) {
	switch inbound {
	case protoResponses:
		var req convert.OpenAIResponsesRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return convert.ResponsesRequestToChatCompletionsRequest(&req)
	default:
		var req convert.GeneralOpenAIRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return &req, nil
	}
}

func marshalMap(v interface{}) (map[string]interface{}, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var m map[string]interface{}
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	return m, nil
}

// convertUsageToProxy 将 convert.Usage 映射到代理日志用的 usage 形态。
func convertUsageToProxy(u *convert.Usage) (prompt, completion, cached int) {
	if u == nil {
		return 0, 0, 0
	}
	prompt = u.PromptTokens
	if prompt == 0 {
		prompt = u.InputTokens
	}
	completion = u.CompletionTokens
	if completion == 0 {
		completion = u.OutputTokens
	}
	// chat->responses 转写时缓存命中数落在 InputTokensDetails 里；
	// DeepSeek 兼容网关则可能只返回顶层 prompt_cache_hit_tokens。
	cached = u.PromptTokensDetails.CachedTokens
	if cached == 0 && u.InputTokensDetails != nil {
		cached = u.InputTokensDetails.CachedTokens
	}
	if cached == 0 {
		cached = u.PromptCacheHitTokens
	}
	return prompt, completion, cached
}

// transpileResponse 在 inbound 协议与目标协议不一致时，将上游响应转写为客户端
// 期望的协议后回传，并统计 usage 写请求日志。
func (a *App) transpileResponse(w http.ResponseWriter, r *http.Request, h *handlerCtx, p *Provider, res *http.Response, inbound, target, model string) {
	for k, vv := range res.Header {
		lk := strings.ToLower(k)
		if lk == "transfer-encoding" || lk == "content-encoding" || lk == "content-length" {
			continue
		}
		for _, v := range vv {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(res.StatusCode)

	stream := isStream(res)
	rw := redact.NewResponseRestoringWriter(w, h.redact, stream)
	defer func() {
		_ = rw.Flush()
		rw.FlushWriter()
	}()
	if h.logDetail != "off" {
		h.proxyLog(a, logging.LevelInfo, "[API Proxy Complete] Status "+itoa(res.StatusCode)+" ("+spanMs(h.start)+") -> "+p.Name+" [converted "+inbound+"->"+target+"]")
	}

	var prompt, completion, cached int
	resModel := model
	upstreamModel := ""
	errMsg := ""

	if !stream {
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		out, usage, _, err := convertResponseBody(inbound, target, body)
		if err != nil {
			errMsg = "conversion error: " + err.Error()
			a.logRequest(h, p.Name, resModel, 502, 0, 0, 0, 0, false, errMsg)
			return
		}
		upstreamModel = extractModelJSON(body)
		prompt, completion, cached = convertUsageToProxy(usage)
		h.upstreamModel = upstreamModel
		_, _ = rw.Write(out)
		_ = rw.Flush()
		a.logRequest(h, p.Name, resModel, res.StatusCode, prompt, completion, cached, prompt+completion, false, "")
		return
	}

	// 流式：上游协议 -> Chat chunk 中转 -> 入站协议。
	st := newStreamConvertState(inbound, target, model)

	reader := bufio.NewReader(res.Body)
	var buf bytes.Buffer
	var ttft UsageParser
	for {
		line, err := reader.ReadString('\n')
		buf.WriteString(line)
		if err != nil && line == "" {
			break
		}
		if !strings.HasSuffix(buf.String(), "\n\n") && err == nil {
			continue
		}
		eventBlock := buf.String()
		buf.Reset()
		dataJSON := extractSSEData(eventBlock)
		if dataJSON == "" {
			if err != nil {
				break
			}
			continue
		}
		if m := extractModelJSON([]byte(dataJSON)); m != "" {
			upstreamModel = m
		}
		if h.firstTokenMS == 0 {
			ttft.Push("data: " + dataJSON + "\n")
			if ttft.HasContent {
				h.firstTokenMS = int(time.Since(h.start).Milliseconds())
				if h.firstTokenMS < 1 {
					h.firstTokenMS = 1
				}
			}
		}
		for _, c := range transpileSSEEvent(st, dataJSON) {
			if _, werr := rw.Write([]byte(c)); werr != nil {
				errMsg = "client closed connection"
				break
			}
			rw.FlushWriter()
		}
		if err != nil {
			break
		}
	}
	res.Body.Close()

	finalChunks := st.finalizeUpstream()
	st.writeChatChunks(rw, finalChunks)
	switch st.inbound {
	case protoResponses:
		st.writeResponsesEvents(rw, convert.FinalizeChatCompletionsStreamToResponses(st.chatToResponses))
	case protoClaude:
		for _, ev := range st.chatToClaude.Finalize() {
			if b, e := json.Marshal(ev); e == nil {
				_, _ = rw.Write([]byte("event: " + ev.Type + "\ndata: " + string(b) + "\n\n"))
			}
		}
	default:
		_, _ = rw.Write([]byte("data: [DONE]\n\n"))
	}
	_ = rw.Flush()
	rw.FlushWriter()
	usage := st.usage()
	prompt, completion, cached = convertUsageToProxy(usage)
	h.upstreamModel = upstreamModel
	a.logRequest(h, p.Name, resModel, res.StatusCode, prompt, completion, cached, prompt+completion, true, errMsg)
}

// streamConvertState 以 Chat Completions chunk 为中转，把上游协议流式事件
// 转写为客户端入站协议。
type streamConvertState struct {
	inbound         string
	target          string
	responses       *convert.ResponsesToChatStreamState
	claude          *convert.ClaudeToChatStreamState
	chatToResponses *convert.ChatToResponsesStreamState
	chatToClaude    *convert.ChatToClaudeStreamState
}

func newStreamConvertState(inbound, target, model string) *streamConvertState {
	st := &streamConvertState{inbound: inbound, target: target}
	switch target {
	case protoResponses:
		st.responses = convert.NewResponsesToChatStreamState(model, true)
	case protoClaude:
		st.claude = convert.NewClaudeToChatStreamState()
	}
	if inbound == protoResponses {
		st.chatToResponses = convert.NewChatToResponsesStreamState("", model)
	}
	if inbound == protoClaude {
		st.chatToClaude = convert.NewChatToClaudeStreamState(model)
	}
	return st
}

// transpileSSEEvent 将单个上游 SSE data 帧转写为客户端协议的一段 SSE 文本。
func transpileSSEEvent(st *streamConvertState, dataJSON string) []string {
	if strings.TrimSpace(dataJSON) == "[DONE]" {
		return nil
	}
	var chunks []convert.ChatCompletionsStreamResponse
	switch st.target {
	case protoClaude:
		var event convert.ClaudeResponse
		if err := json.Unmarshal([]byte(dataJSON), &event); err != nil {
			return nil
		}
		chunk, err := st.claude.ConvertChunk(&event)
		if err != nil || chunk == nil {
			return nil
		}
		chunks = []convert.ChatCompletionsStreamResponse{*chunk}
	case protoResponses:
		var event convert.ResponsesStreamResponse
		if err := json.Unmarshal([]byte(dataJSON), &event); err != nil {
			return nil
		}
		converted, _ := convert.ResponsesStreamEventToChatChunks(&event, st.responses)
		chunks = converted
	default:
		var chunk convert.ChatCompletionsStreamResponse
		if err := json.Unmarshal([]byte(dataJSON), &chunk); err != nil {
			return nil
		}
		chunks = []convert.ChatCompletionsStreamResponse{chunk}
	}
	return st.renderChatChunks(chunks)
}

func (st *streamConvertState) renderChatChunks(chunks []convert.ChatCompletionsStreamResponse) []string {
	var out []string
	if st.inbound == protoClaude {
		if st.chatToClaude == nil {
			return nil
		}
		for i := range chunks {
			for _, ev := range st.chatToClaude.ConvertChunk(&chunks[i]) {
				if b, e := json.Marshal(ev); e == nil {
					out = append(out, "event: "+ev.Type+"\ndata: "+string(b)+"\n\n")
				}
			}
		}
		return out
	}
	if st.inbound == protoResponses {
		for i := range chunks {
			events, err := convert.ChatCompletionsStreamChunkToResponsesEvents(&chunks[i], st.chatToResponses)
			if err != nil {
				continue
			}
			for _, ev := range events {
				if b, e := json.Marshal(ev.Payload); e == nil {
					out = append(out, "event: "+ev.Type+"\ndata: "+string(b)+"\n\n")
				}
			}
		}
		return out
	}
	for i := range chunks {
		if b, e := json.Marshal(chunks[i]); e == nil {
			out = append(out, "data: "+string(b)+"\n\n")
		}
	}
	return out
}

func (st *streamConvertState) writeChatChunks(w http.ResponseWriter, chunks []convert.ChatCompletionsStreamResponse) {
	for _, c := range st.renderChatChunks(chunks) {
		_, _ = w.Write([]byte(c))
	}
}

func (st *streamConvertState) writeResponsesEvents(w http.ResponseWriter, events []convert.ChatToResponsesStreamEvent) {
	for _, ev := range events {
		if b, e := json.Marshal(ev.Payload); e == nil {
			_, _ = w.Write([]byte("event: " + ev.Type + "\ndata: " + string(b) + "\n\n"))
		}
	}
}

func (st *streamConvertState) finalizeUpstream() []convert.ChatCompletionsStreamResponse {
	switch st.target {
	case protoResponses:
		return convert.FinalizeResponsesToChatStream(st.responses)
	case protoClaude:
		return st.claude.Finalize()
	default:
		return nil
	}
}

func (st *streamConvertState) usage() *convert.Usage {
	switch {
	case st.chatToClaude != nil:
		return st.chatToClaude.Usage
	case st.responses != nil:
		return st.responses.Usage
	case st.claude != nil:
		return st.claude.Usage
	case st.chatToResponses != nil:
		return st.chatToResponses.Usage
	default:
		return nil
	}
}

// extractModelJSON 从上游响应 JSON/SSE data 中提取真实模型名，
// 兼容 chat 顶层 model 与 responses 的 response.model 嵌套结构，
// 以及 {"Type":...,"Payload":...} 的网关信封。
func extractModelJSON(data []byte) string {
	var envelope struct {
		Payload json.RawMessage `json:"Payload"`
	}
	if err := json.Unmarshal(data, &envelope); err == nil {
		if payload := bytes.TrimSpace(envelope.Payload); len(payload) > 0 && payload[0] == '{' {
			return extractModelJSON(payload)
		}
	}
	var obj struct {
		Model   string `json:"model"`
		Message *struct {
			Model string `json:"model"`
		} `json:"message"`
		Response *struct {
			Model string `json:"model"`
		} `json:"response"`
	}
	if err := json.Unmarshal(data, &obj); err != nil {
		return ""
	}
	if obj.Model != "" {
		return obj.Model
	}
	if obj.Message != nil && obj.Message.Model != "" {
		return obj.Message.Model
	}
	if obj.Response != nil {
		return obj.Response.Model
	}
	return ""
}

// convertResponseBody 转写非流式响应体。
func convertResponseBody(inbound, target string, raw []byte) (out []byte, usage *convert.Usage, resModel string, err error) {
	switch {
	case inbound == protoChat && target == protoResponses:
		var resp convert.OpenAIResponsesResponse
		if e := json.Unmarshal(raw, &resp); e != nil {
			return nil, nil, "", e
		}
		conv, u, e := convert.ResponsesResponseToChatCompletionsResponse(&resp, resp.ID)
		if e != nil {
			return nil, nil, "", e
		}
		b, _ := json.Marshal(conv)
		return b, u, conv.Model, nil
	case inbound == protoResponses && target == protoChat:
		var resp convert.OpenAITextResponse
		if e := json.Unmarshal(raw, &resp); e != nil {
			return nil, nil, "", e
		}
		conv, u, e := convert.ChatCompletionsResponseToResponsesResponse(&resp, resp.Id)
		if e != nil {
			return nil, nil, "", e
		}
		b, _ := json.Marshal(conv)
		return b, u, conv.Model, nil
	case inbound == protoClaude && target == protoChat:
		var resp convert.OpenAITextResponse
		if e := json.Unmarshal(raw, &resp); e != nil {
			return nil, nil, "", e
		}
		conv := convert.ResponseChat2Claude(&resp)
		b, _ := json.Marshal(conv)
		return b, convert.UsageFromChatUsage(&resp.Usage), conv.Model, nil
	case inbound == protoClaude && target == protoResponses:
		var resp convert.OpenAIResponsesResponse
		if e := json.Unmarshal(raw, &resp); e != nil {
			return nil, nil, "", e
		}
		chatResp, usage, e := convert.ResponsesResponseToChatCompletionsResponse(&resp, resp.ID)
		if e != nil {
			return nil, nil, "", e
		}
		conv := convert.ResponseChat2Claude(chatResp)
		b, _ := json.Marshal(conv)
		return b, usage, conv.Model, nil
	case target == protoClaude:
		var resp convert.ClaudeResponse
		if e := json.Unmarshal(raw, &resp); e != nil {
			return nil, nil, "", e
		}
		chatResp := convert.ResponseClaude2OpenAI(&resp)
		u := convert.UsageFromClaudeUsage(resp.Usage)
		if inbound == protoChat {
			b, _ := json.Marshal(chatResp)
			return b, u, chatResp.Model, nil
		}
		conv, cu, e := convert.ChatCompletionsResponseToResponsesResponse(chatResp, chatResp.Id)
		if e != nil {
			return nil, nil, "", e
		}
		b, _ := json.Marshal(conv)
		return b, cu, conv.Model, nil
	}
	return raw, nil, "", nil
}

// extractSSEData 从一个 SSE 事件块中提取 data: 负载 JSON（忽略 event:/注释行）。
func extractSSEData(block string) string {
	lines := strings.Split(block, "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "data:") {
			return strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		}
	}
	return ""
}

// persistDiscoveredProtocol 将探测成功的 (provider, model) -> protocol 写入配置。
func (a *App) persistDiscoveredProtocol(providerID, model, proto string) {
	_ = a.Cfg.Update(func(c *domain.Config) {
		for i := range c.Providers {
			if c.Providers[i].ID == providerID {
				if m := c.Providers[i].ModelByID(model); m != nil {
					m.Protocol = proto
				}
				return
			}
		}
	})
}
