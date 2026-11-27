package proxy

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"llmproxy/internal/auth"
	"llmproxy/internal/logging"
)

// HandleCountTokens 为 Claude Code 的 POST /v1/messages/count_tokens 提供
// 本地近似估算。不同上游的 tokenizer 无法统一，这里按整段请求 JSON 的
// 字符数 / 4 估算，足以支撑 Claude Code 的上下文预算判断。
func (a *App) HandleCountTokens(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	cfg := a.Cfg.Get()
	apiKey := auth.ExtractBearer(r.Header.Get("Authorization"))
	if apiKey == "" {
		apiKey = strings.TrimSpace(r.Header.Get("x-api-key"))
	}
	ok, clientIP, _ := authorizeRequest(cfg, r, apiKey)
	if !ok {
		a.Logger.Log(logging.LevelError, "Virtual key validation failed for token count from "+clientIP, "proxy", ShortID())
		writeInboundError(w, http.StatusUnauthorized, protoClaude, "Unauthorized: Invalid or missing virtual key")
		return
	}

	limit := int64(cfg.MaxRequestBodyMB)
	if limit <= 0 {
		limit = 10
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, limit*1024*1024+1))
	if err != nil {
		writeInboundError(w, http.StatusBadRequest, protoClaude, "Invalid request body")
		return
	}
	if int64(len(data)) > limit*1024*1024 {
		writeInboundError(w, http.StatusRequestEntityTooLarge, protoClaude, "Request body too large")
		return
	}

	// 只在 JSON 合法时估算；非法 JSON 也返回一个保守值，避免 Claude Code
	// 因 count_tokens 失败而中断会话。
	var body map[string]any
	_ = json.Unmarshal(data, &body)

	// 去掉 model/stream 等不参与上下文计费的字段后再估算。
	payload := make(map[string]any, len(body))
	for k, v := range body {
		switch k {
		case "model", "stream", "max_tokens", "metadata":
			continue
		default:
			payload[k] = v
		}
	}
	encoded, _ := json.Marshal(payload)
	estimate := len(encoded) / 4
	if estimate < 1 {
		estimate = 1
	}
	writeJSON(w, http.StatusOK, map[string]int{"input_tokens": estimate})
}

// writeInboundError 按客户端入站协议输出错误体：Claude 客户端期望
// {"type":"error","error":{"type":...,"message":...}}。
func writeInboundError(w http.ResponseWriter, status int, inbound, msg string) {
	if inbound == protoClaude {
		writeJSON(w, status, map[string]any{
			"type": "error",
			"error": map[string]string{
				"type":    claudeErrorType(status),
				"message": msg,
			},
		})
		return
	}
	writeJSON(w, status, map[string]string{"error": msg})
}

func claudeErrorType(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "invalid_request_error"
	case http.StatusUnauthorized:
		return "authentication_error"
	case http.StatusForbidden:
		return "permission_error"
	case http.StatusNotFound:
		return "not_found_error"
	case http.StatusRequestEntityTooLarge:
		return "request_too_large"
	case http.StatusTooManyRequests:
		return "rate_limit_error"
	case http.StatusGatewayTimeout:
		return "timeout_error"
	default:
		if status >= 500 {
			return "api_error"
		}
		return "invalid_request_error"
	}
}
