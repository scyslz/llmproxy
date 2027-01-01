package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"strings"
	"time"

	"llmproxy/internal/auth"
	"llmproxy/internal/circuit"
	"llmproxy/internal/config"
	"llmproxy/internal/domain"
	"llmproxy/internal/lazyhealth"
	"llmproxy/internal/logging"
	"llmproxy/internal/logstore"
	"llmproxy/internal/redact"
)

const (
	scopeChat        = "chat"
	scopeResponses   = "responses"
	scopePassthrough = "passthrough"
)

// isBreakerFailure reports whether an upstream status should trip the circuit
// breaker. Client errors (400/401/403/404/422...) only degrade the current
// request; they are usually configuration or request issues, not provider
// outages. Network errors and timeouts surface as 502/504 and are covered.
func isBreakerFailure(status int) bool {
	return status == http.StatusRequestTimeout ||
		status == http.StatusTooManyRequests ||
		status >= 500
}

// App 承载代理转发所需的状态（配置、熔断器、上游客户端、日志、健康状态）。
type App struct {
	Cfg     *config.Manager
	Breaker *circuit.Breaker
	Client  *Client
	Logger  *logging.Logger
	ReqLog  *logstore.RequestStore
	Health  *lazyhealth.Tracker
	Redact  *redactionHolder
}

// NewApp 构造代理引擎。
func NewApp(cfg *config.Manager, br *circuit.Breaker, cl *Client,
	log *logging.Logger, req *logstore.RequestStore, health *lazyhealth.Tracker) *App {
	return &App{Cfg: cfg, Breaker: br, Client: cl, Logger: log, ReqLog: req, Health: health, Redact: newRedactionHolder(cfg)}
}

// handlerCtx 携带单次转发所需上下文。
type handlerCtx struct {
	start         time.Time
	origPath      string
	method        string
	requestID     string
	cfg           *domain.Config
	redact        *redact.Engine
	logDetail     string
	logBody       bool
	apiKey        string
	keyName       string
	reqModel      string
	upstreamModel string
	firstTokenMS  int
	userAgent     string
	anthropicBeta string
	degradedFrom  []string
	timedOut      bool
	lastStatus    int
	lastProvider  string
	failureLogged bool
	redactSummary string
}

func (h *handlerCtx) proxyLog(a *App, level, msg string) {
	if h.logDetail != "off" {
		a.Logger.Log(level, msg, "proxy", h.requestID)
	}
}

// enabledCandidates 全局模式下取 enabled provider 作为候选链。
func enabledCandidates(ps []domain.Provider) []*Provider {
	var out []*Provider
	for _, p := range ps {
		pp := p
		if p.Enabled {
			out = append(out, ProviderFromDomain(&pp))
		}
	}
	return out
}

func ProviderFromDomain(p *domain.Provider) *Provider {
	return &Provider{
		ID:                p.ID,
		Name:              p.Name,
		BaseURL:           p.BaseURL,
		APIKey:            p.APIKey,
		Models:            p.Models,
		ChatEndpoint:      p.ChatEndpoint,
		ResponsesEndpoint: p.ResponsesEndpoint,
		MessagesEndpoint:  p.MessagesEndpoint,
		DefaultModel:      p.DefaultModel,
		Protocol:          p.Protocol,
		Timeout:           time.Duration(p.Timeout) * time.Millisecond,
		Concurrency:       p.Concurrency,
	}
}

// selectCandidates 解析 virtual key 并返回候选 provider 链与绑定标记。
// 返回 (候选, 已绑定, 来自Group)。key 的 groupId 优先：展开为组内有序 provider 链；
// 无 groupId 时回退 providerIds；再回退全局 enabled 集合。
func (a *App) selectCandidates(cfg *domain.Config, apiKey string, keyName *string) ([]*Provider, bool, bool) {
	if apiKey != "" {
		for i := range cfg.Keys {
			if cfg.Keys[i].Key == apiKey {
				if keyName != nil {
					*keyName = cfg.Keys[i].Name
				}
				vk := &cfg.Keys[i]
				if vk.GroupID != "" {
					if group := findGroup(cfg, vk.GroupID); group != nil {
						cands := []*Provider{}
						for _, e := range group.Entries {
							for j := range cfg.Providers {
								if cfg.Providers[j].ID == e.ProviderID {
									pp := cfg.Providers[j]
									p := ProviderFromDomain(&pp)
									if len(e.Models) > 0 {
										p.DefaultModel = e.Models[0]
									}
									cands = append(cands, p)
									break
								}
							}
						}
						return cands, true, true
					}
					// groupId references nonexistent group -> fall through to providerIds
				}
				if len(vk.ProviderIDs) > 0 {
					isAll := false
					for _, id := range vk.ProviderIDs {
						if id == "all" || id == "*" {
							isAll = true
							break
						}
					}
					if !isAll {
						cands := []*Provider{}
						for _, id := range vk.ProviderIDs {
							for j := range cfg.Providers {
								if cfg.Providers[j].ID == id {
									pp := cfg.Providers[j]
									cands = append(cands, ProviderFromDomain(&pp))
									break
								}
							}
						}
						return cands, true, false
					}
				}
				return enabledCandidates(cfg.Providers), false, false
			}
		}
	}
	return enabledCandidates(cfg.Providers), false, false
}

func keyMatched(cfg *domain.Config, apiKey string) bool {
	if apiKey == "" {
		return false
	}
	for _, k := range cfg.Keys {
		if k.Key == apiKey {
			return true
		}
	}
	return false
}

func authorizeRequest(cfg *domain.Config, r *http.Request, apiKey string) (ok bool, clientIP string, bypassByIP bool) {
	// 内外网判别：反代会写 X-Real-IP / X-Forwarded-For，直连不会带。
	// 带转发头 => 外网流量，不走白名单，必须持有效 key；
	// 不带 => 内网直连，用 TCP 对端（不可伪造）匹配白名单。
	if external := r.Header.Get("X-Real-IP") != "" || r.Header.Get("X-Forwarded-For") != ""; external {
		if keyMatched(cfg, apiKey) {
			return true, "", false
		}
		if !cfg.EnableVirtualKey || len(cfg.Keys) == 0 {
			return true, "", false
		}
		return false, "", false
	}
	clientIP = auth.ClientIP(r)
	// 本机回环直连默认可信。
	if ip := net.ParseIP(clientIP); ip != nil && ip.IsLoopback() {
		return true, clientIP, true
	}
	if !cfg.EnableVirtualKey {
		return true, clientIP, false
	}
	if auth.IPAllowed(clientIP, cfg.AllowedIPs) {
		return true, clientIP, true
	}
	if keyMatched(cfg, apiKey) {
		return true, clientIP, false
	}
	if len(cfg.Keys) == 0 {
		return true, clientIP, false
	}
	return false, clientIP, false
}

func findGroup(cfg *domain.Config, id string) *domain.ProviderGroup {
	for i := range cfg.Groups {
		if cfg.Groups[i].ID == id {
			return &cfg.Groups[i]
		}
	}
	return nil
}

// sem 返回 provider 维度的全局信号量（registry 跨配置变更保留）。
func (a *App) Sem(providerID string, concurrency int) *Semaphore {
	return globalSemaphore(providerID, concurrency)
}

// AttemptResult 是对单个 provider 一次转发（含协议探测）的结果。
type AttemptResult struct {
	Resp             *http.Response
	Cancel           context.CancelFunc
	Aborted          bool
	Reason           string
	Status           int
	TimeoutErr       bool
	Inbound          string
	Target           string
	CandModel        string
	ConversionFailed bool
}

// attemptProvider 对单个 provider 执行模型替换、协议转换、转发与协议翻转探测。
func (a *App) attemptProvider(h *handlerCtx, p *Provider, reqBody map[string]interface{}, origModel string, clientCtx context.Context) AttemptResult {
	candBody := reqBody
	candModel := origModel
	if (h.method == "POST" || h.method == "PUT") && candModel != "" {
		if !p.HasModel(candModel) && len(p.Models) > 0 {
			fallback := orDefault(p.DefaultModel, p.ModelIDs()[0])
			if h.logDetail == "all" {
				h.proxyLog(a, logging.LevelWarn, "[API Proxy] Model '"+candModel+"' not supported by provider '"+p.Name+"'. Substituting with fallback '"+fallback+"'.")
			}
			cb := make(map[string]interface{}, len(candBody)+1)
			for k, v := range candBody {
				cb[k] = v
			}
			cb["model"] = fallback
			candBody = cb
			candModel = fallback
		}
	}
	h.reqModel = candModel

	inbound := inboundProtocol(h.origPath)
	target, known := p.upstreamProtocol(candModel)
	probe := false
	if !known {
		target = inbound
		probe = true
	}

	attemptBody := candBody
	if inbound != target {
		convBody, cerr := convertRequestBody(inbound, target, candBody)
		if cerr != nil {
			h.proxyLog(a, logging.LevelError, "[API Proxy] request conversion failed: "+cerr.Error())
			a.logRequest(h, p.Name, candModel, 400, 0, 0, 0, 0, false, cerr.Error())
			h.proxyLog(a, logging.LevelWarn, "[API Proxy Degrade] "+p.Name+" failed: conversion error, trying next provider")
			return AttemptResult{Reason: cerr.Error(), Status: 400, Inbound: inbound, Target: target, CandModel: candModel, ConversionFailed: true}
		}
		attemptBody = convBody
	}

	targetURL := buildTargetURL(p, target)
	sub := targetSubPath(target)
	cfgPath := p.ChatEndpoint
	switch target {
	case protoResponses:
		cfgPath = p.ResponsesEndpoint
	case protoClaude:
		cfgPath = p.MessagesEndpoint
	}
	realPath := cfgPath
	if realPath == "" {
		realPath = sub
	}
	h.proxyLog(a, logging.LevelInfo, "[API Proxy Forward] "+h.method+" "+h.origPath+" -> "+p.Name+
		" ("+orDefault(candModel, "default")+")"+
		ifAny(h.keyName != "", " [Key: "+h.keyName+"]", "")+
		ifAny(inbound != target, " [convert "+inbound+"->"+target+"]", "")+
		" [=> "+realPath+"]")
	if h.logDetail == "all" {
		h.proxyLog(a, logging.LevelInfo, "[API Proxy Request URL] "+h.method+" "+targetURL)
	}
	// Request Body 仅在 all 模式预先打印；error 模式需等状态码已知后、
	// 仅非 2xx 才在 forwardOnce 失败分支中补打，避免 200 成功请求也被打印。
	if h.logBody && h.logDetail == "all" && (h.method == "POST" || h.method == "PUT") && attemptBody != nil {
		if b, err := json.Marshal(attemptBody); err == nil {
			h.proxyLog(a, logging.LevelInfo, "[API Proxy Request Body] "+string(b))
		}
	}

	sem := a.Sem(p.ID, p.Concurrency)
	res, cancelFn, aborted, reason, status, timeoutErr := a.forwardOnce(h, p, attemptBody, targetURL, clientCtx, sem, target)
	if aborted {
		return AttemptResult{Aborted: true, Inbound: inbound, Target: target, CandModel: candModel}
	}
	if res != nil {
		return AttemptResult{Resp: res, Cancel: cancelFn, Status: status, Inbound: inbound, Target: target, CandModel: candModel}
	}

	if probe && status != 200 {
		flipped := protoChat
		if target == protoChat {
			flipped = protoResponses
		}
		convBody, cerr := convertRequestBody(inbound, flipped, candBody)
		if cerr == nil {
			probeURL := buildTargetURL(p, flipped)
			probeRealPath := p.ChatEndpoint
			if flipped == protoResponses {
				probeRealPath = p.ResponsesEndpoint
			}
			if probeRealPath == "" {
				probeRealPath = targetSubPath(flipped)
			}
			h.proxyLog(a, logging.LevelInfo, "[API Proxy Forward] "+h.method+" "+h.origPath+" -> "+p.Name+
				" ("+orDefault(candModel, "default")+")"+
				ifAny(h.keyName != "", " [Key: "+h.keyName+"]", "")+
				ifAny(inbound != flipped, " [convert "+inbound+"->"+flipped+"]", "")+
				" [=> "+probeRealPath+"]")
			if h.logDetail == "all" {
				h.proxyLog(a, logging.LevelInfo, "[API Proxy Request URL] "+h.method+" "+probeURL)
			}
			if h.logBody && h.logDetail == "all" && (h.method == "POST" || h.method == "PUT") && convBody != nil {
				if b, err := json.Marshal(convBody); err == nil {
					h.proxyLog(a, logging.LevelInfo, "[API Proxy Request Body] "+string(b))
				}
			}
			res2, cancel2, ab2, rs2, st2, te2 := a.forwardOnce(h, p, convBody, probeURL, clientCtx, sem, flipped)
			if ab2 {
				return AttemptResult{Aborted: true, Inbound: inbound, Target: flipped, CandModel: candModel}
			}
			if res2 != nil {
				a.persistDiscoveredProtocol(p.ID, candModel, flipped)
				h.proxyLog(a, logging.LevelInfo, "[API Proxy] protocol probe succeeded by flipping to '"+flipped+"' ("+p.Name+"/"+candModel+") [=> "+probeRealPath+"]")
				return AttemptResult{Resp: res2, Cancel: cancel2, Status: st2, Inbound: inbound, Target: flipped, CandModel: candModel}
			}
			status = st2
			timeoutErr = te2
			reason = rs2
			target = flipped
		}
	}

	return AttemptResult{Reason: reason, Status: status, TimeoutErr: timeoutErr, Inbound: inbound, Target: target, CandModel: candModel}
}

// ProbeChat 用与 HandleProxy 相同的转发/协议探测路径探测单个 provider+model，并写入代理日志。
func (a *App) ProbeChat(ctx context.Context, p *Provider, model string, fromGroup bool) (ok bool, status int, durationMS int64, errMsg string) {
	start := time.Now()
	cfg := a.Cfg.Get()
	h := &handlerCtx{
		start:     start,
		origPath:  "/v1/chat/completions",
		method:    "POST",
		requestID: ShortID(),
		cfg:       cfg,
		logDetail: orDefault(cfg.LogDetail, "basic"),
		logBody:   cfg.LogBody,
		keyName:   "group-test:" + p.ID,
		reqModel:  model,
	}
	h.proxyLog(a, logging.LevelInfo, "[API Proxy] POST /v1/chat/completions initiated (group test:"+p.ID+")")
	body := map[string]interface{}{
		"model":      model,
		"messages":   []map[string]string{{"role": "user", "content": "hi"}},
		"max_tokens": 1000,
	}
	out := a.attemptProvider(h, p, body, model, ctx)
	dur := time.Since(start).Milliseconds()
	if out.Aborted {
		h.proxyLog(a, logging.LevelWarn, "[API Proxy Aborted] Client closed connection ("+spanMs(h.start)+")")
		a.logRequest(h, p.Name, h.reqModel, 499, 0, 0, 0, 0, false, "client closed connection")
		return false, 499, dur, "client closed connection"
	}
	if out.Resp != nil {
		io.Copy(io.Discard, out.Resp.Body)
		out.Resp.Body.Close()
		if out.Cancel != nil {
			out.Cancel()
		}
		// ProbeChat 是诊断/分组测试路径，不写全局熔断器，避免测试动作
		// 冷却线上真实流量。
		if fromGroup && a.Health != nil {
			a.Health.RecordSuccess(p.ID, out.CandModel)
		}
		h.proxyLog(a, logging.LevelInfo, "[API Proxy Complete] Status "+itoa(out.Status)+" ("+spanMs(h.start)+") -> "+p.Name)
		a.logRequest(h, p.Name, out.CandModel, out.Status, 0, 0, 0, 0, false, "")
		return true, out.Status, dur, ""
	}
	if out.ConversionFailed {
		return false, out.Status, dur, out.Reason
	}
	if fromGroup && a.Health != nil {
		a.Health.RecordFailure(p.ID, out.CandModel)
	}
	if out.TimeoutErr {
		h.timedOut = true
	}
	a.logRequest(h, p.Name, out.CandModel, out.Status, 0, 0, 0, 0, false, out.Reason)
	h.proxyLog(a, logging.LevelWarn, "[API Proxy Degrade] "+p.Name+" failed: "+out.Reason)
	return false, out.Status, dur, out.Reason
}

// HandleProxy 处理 /v1/* 的通用转发（候选链降级 + 熔断 + 流式回传）。
func (a *App) HandleProxy(w http.ResponseWriter, r *http.Request) {
	cfg := a.Cfg.Get()
	apiKey := resolveClientKey(cfg, r)
	h := &handlerCtx{
		start:         time.Now(),
		origPath:      r.URL.Path,
		method:        r.Method,
		requestID:     ShortID(),
		cfg:           cfg,
		apiKey:        apiKey,
		userAgent:     r.Header.Get("User-Agent"),
		anthropicBeta: r.Header.Get("anthropic-beta"),
	}
	h.logDetail = orDefault(h.cfg.LogDetail, "basic")
	h.logBody = h.cfg.LogBody
	h.redact = a.Redact.current()
	h.proxyLog(a, logging.LevelInfo, "[API Proxy] "+h.method+" "+h.origPath+" initiated")

	// 解析请求体
	var reqBody map[string]interface{}
	var rawBody []byte
	if h.method == "POST" || h.method == "PUT" {
		limit := int64(h.cfg.MaxRequestBodyMB)
		if limit <= 0 {
			limit = 10
		}
		limitBytes := limit * 1024 * 1024
		data, err := io.ReadAll(io.LimitReader(r.Body, limitBytes+1))
		inbound := inboundProtocol(h.origPath)
		if err != nil {
			writeInboundError(w, 400, inbound, "Invalid request body")
			return
		}
		if int64(len(data)) > limitBytes {
			writeInboundError(w, 413, inbound, "Request body too large")
			return
		}
		rawBody = data
		if len(data) > 0 {
			if err := json.Unmarshal(data, &reqBody); err != nil {
				if isConvertPath(h.origPath) {
					writeInboundError(w, 400, inboundProtocol(h.origPath), "Invalid JSON body")
					return
				}
				reqBody = nil
			} else if reqBody != nil {
				// Always attribute the current engine, even when redaction is
				// off, so requestModel capture below never dereferences nil.
				h.redact = a.Redact.current()
				if h.redact.Active() {
					// Redact once, before protocol conversion, provider fallback and
					// logging. Shadow mode only counts detections without rewriting.
					if h.redact.Enforce() {
						report := h.redact.RedactBodyReport(reqBody, h.origPath)
						h.redactSummary = redact.FormatReport("redaction enforced:", report)
						if b, err := json.Marshal(reqBody); err == nil {
							rawBody = b
						}
					} else {
						report := h.redact.ShadowBodyReport(reqBody, h.origPath)
						h.redactSummary = redact.FormatReport("redaction shadow:", report)
					}
					if h.redactSummary != "" {
						// Counts only (rule names + hit counts), never secret values.
						h.proxyLog(a, logging.LevelInfo, "[API Proxy Redaction] "+h.redactSummary)
					}
				} else if model, ok := reqBody["model"].(string); ok {
					h.reqModel = model
				}
			}
		}
	} else {
		_, _ = io.Copy(io.Discard, r.Body)
	}

	ok, clientIP, _ := authorizeRequest(h.cfg, r, h.apiKey)
	if !ok {
		a.Logger.Log(logging.LevelError, "Virtual key validation failed for request to "+h.origPath+" from "+clientIP, "proxy", h.requestID)
		writeInboundError(w, 401, inboundProtocol(h.origPath), "Unauthorized: Invalid or missing virtual key")
		return
	}
	if h.cfg.EnableVirtualKey && len(h.cfg.Keys) == 0 && !keyMatched(h.cfg, h.apiKey) && !auth.IPAllowed(clientIP, h.cfg.AllowedIPs) {
		h.proxyLog(a, logging.LevelWarn, "Virtual key mode enabled but no keys configured. Proceeding with default routing.")
	}

	cands, _, fromGroup := a.selectCandidates(h.cfg, h.apiKey, &h.keyName)
	if len(cands) == 0 {
		msg := "No active provider enabled or allowed for request to " + h.origPath
		if h.apiKey != "" {
			msg = "No enabled provider available for the bound virtual key on " + h.origPath
		}
		h.proxyLog(a, logging.LevelError, msg)
		a.logRequest(h, "", h.reqModel, 503, 0, 0, 0, 0, false, msg)
		writeInboundError(w, 503, inboundProtocol(h.origPath), "Service Unavailable: No provider enabled/authorized")
		return
	}

	if reqBody != nil {
		if model, ok := reqBody["model"].(string); ok {
			h.reqModel = model
		}
	}
	// Claude 客户端从 /v1/models 拿到的是自动加前缀的可见 ID；转发上游前
	// 还原为配置里的真实模型名。
	if h.reqModel != "" {
		if resolved := resolveClaudeModelAlias(cands, h.reqModel); resolved != h.reqModel {
			h.proxyLog(a, logging.LevelInfo, "[API Proxy] Model alias '"+h.reqModel+"' -> '"+resolved+"'")
			h.reqModel = resolved
			reqBody["model"] = resolved
		}
	}
	origModel := h.reqModel

	if !isConvertPath(h.origPath) {
		a.handlePassthrough(w, r, h, cands, fromGroup, rawBody)
		return
	}

	// 熔断按请求协议分域，chat 与 responses 互不影响。
	scope := inboundProtocol(h.origPath)
	for _, p := range cands {
		// Group 路由: 懒探测冷却判断（provider+model 粒度）
		if fromGroup && h.reqModel != "" {
			if a.Health.InCooldown(p.ID, h.reqModel) {
				h.degradedFrom = append(h.degradedFrom, p.Name+" (cooldown/"+h.reqModel+")")
				h.proxyLog(a, logging.LevelWarn, "[API Proxy] Skipping "+p.Name+"/"+h.reqModel+" (in cooldown)")
				continue
			}
		}
		// 全局熔断只作用于非分组路由；分组路由由 lazyhealth 独立管理，
		// 避免一次普通请求的失败拖垮整个分组链。
		if !fromGroup && a.Breaker.InCooldown(p.ID, scope) {
			h.degradedFrom = append(h.degradedFrom, p.Name+" (circuit-breaker/"+scope+")")
			h.proxyLog(a, logging.LevelWarn, "[API Proxy Degrade] Skipping "+p.Name+" ("+scope+" circuit breaker), trying next provider")
			continue
		}

		out := a.attemptProvider(h, p, reqBody, origModel, r.Context())
		if out.Aborted {
			h.proxyLog(a, logging.LevelWarn, "[API Proxy Aborted] Client closed connection ("+spanMs(h.start)+")")
			a.logRequest(h, p.Name, h.reqModel, 499, 0, 0, 0, 0, false, "client closed connection")
			return
		}
		if out.Resp != nil {
			if !fromGroup {
				a.Breaker.RecordSuccess(p.ID, scope)
			}
			if fromGroup {
				a.Health.RecordSuccess(p.ID, out.CandModel)
			}
			if out.Inbound != out.Target {
				a.transpileResponse(w, r, h, p, out.Resp, out.Inbound, out.Target, out.CandModel)
			} else {
				a.streamResponse(w, r, h, p, out.Resp, isStream(out.Resp))
			}
			if out.Cancel != nil {
				out.Cancel()
			}
			return
		}
		if out.ConversionFailed {
			h.degradedFrom = append(h.degradedFrom, p.Name+" (conversion error)")
			h.lastStatus = out.Status
			h.lastProvider = p.Name
			h.failureLogged = true
			continue
		}

		if !fromGroup && isBreakerFailure(out.Status) {
			a.Breaker.RecordFailure(p.ID, scope)
		}
		if fromGroup {
			a.Health.RecordFailure(p.ID, h.reqModel)
		}
		if out.TimeoutErr {
			h.timedOut = true
		}
		h.degradedFrom = append(h.degradedFrom, p.Name+" ("+out.Reason+")")
		h.lastStatus = out.Status
		h.lastProvider = p.Name
		h.failureLogged = true
		a.logRequest(h, p.Name, out.CandModel, out.Status, 0, 0, 0, 0, false, out.Reason)
		h.proxyLog(a, logging.LevelWarn, "[API Proxy Degrade] "+p.Name+" failed: "+out.Reason+", trying next provider")
	}

	// 全部失败
	last := "all providers failed"
	if len(h.degradedFrom) > 0 {
		last = h.degradedFrom[len(h.degradedFrom)-1]
	}
	status := 502
	errMsg := "Provider gateway error: " + last
	if h.timedOut {
		status = 504
		errMsg = "Upstream timeout: " + last
	} else if h.lastStatus >= 400 {
		status = h.lastStatus
		errMsg = "Provider gateway error: " + last
	}
	h.proxyLog(a, levelFor(h.timedOut), "[API Proxy "+
		ifAny(h.timedOut, "Timeout", "Error")+"] All providers failed: "+last+" ("+spanMs(h.start)+")")
	if !h.failureLogged {
		a.logRequest(h, h.lastProvider, h.reqModel, status, 0, 0, 0, 0, false, last)
	}
	writeInboundError(w, status, inboundProtocol(h.origPath), errMsg)
}

func (a *App) handlePassthrough(w http.ResponseWriter, r *http.Request, h *handlerCtx, cands []*Provider, fromGroup bool, rawBody []byte) {
	var p *Provider
	for _, cand := range cands {
		if fromGroup && h.reqModel != "" && a.Health.InCooldown(cand.ID, h.reqModel) {
			continue
		}
		if !fromGroup && a.Breaker.InCooldown(cand.ID, scopePassthrough) {
			continue
		}
		p = cand
		break
	}
	if p == nil {
		msg := "No available provider for passthrough to " + h.origPath
		h.proxyLog(a, logging.LevelError, msg)
		a.logRequest(h, "", h.reqModel, 503, 0, 0, 0, 0, false, msg)
		writeJSON(w, 503, map[string]string{"error": "Service Unavailable: No provider available for passthrough"})
		return
	}
	targetURL := buildPassthroughURL(p.BaseURL, r.URL.Path)
	if r.URL.RawQuery != "" {
		targetURL += "?" + r.URL.RawQuery
	}
	hdr := http.Header{}
	if ct := r.Header.Get("Content-Type"); ct != "" {
		hdr.Set("Content-Type", ct)
	} else {
		hdr.Set("Content-Type", "application/json")
	}
	if h.apiKey != "" {
		hdr.Set("Authorization", "Bearer "+h.apiKey)
	} else if p.APIKey != "" {
		hdr.Set("Authorization", "Bearer "+p.APIKey)
	}
	for _, k := range []string{"Accept", "Accept-Encoding", "User-Agent"} {
		if v := r.Header.Get(k); v != "" {
			hdr.Set(k, v)
		}
	}
	// On the passthrough path the response body is copied byte-for-byte, so
	// honour the client's encoding negotiation. (Converted paths always parse
	// upstream bodies and therefore never ask for compressed responses.)
	sem := a.Sem(p.ID, p.Concurrency)
	if sem != nil {
		sem.Acquire()
		defer sem.Release()
	}
	ctx, cancel := context.WithCancel(r.Context())
	headersDone := make(chan struct{})
	timeoutErrState := false
	if p.Timeout > 0 {
		t := time.AfterFunc(p.Timeout, func() {
			select {
			case <-headersDone:
			default:
				timeoutErrState = true
				cancel()
			}
		})
		defer t.Stop()
	}
	var bodyReader io.Reader
	if len(rawBody) > 0 {
		bodyReader = bytes.NewReader(rawBody)
	}
	resp, err := a.Client.Do(ctx, h.method, targetURL, hdr, bodyReader, 0)
	close(headersDone)
	if err != nil {
		cancel()
		if r.Context().Err() == context.Canceled {
			a.logRequest(h, p.Name, h.reqModel, 499, 0, 0, 0, 0, false, "client closed connection")
			return
		}
		if timeoutErrState {
			if !fromGroup {
				a.Breaker.RecordFailure(p.ID, scopePassthrough)
			}
			a.logRequest(h, p.Name, h.reqModel, 504, 0, 0, 0, 0, false, "timeout after "+p.Timeout.String())
			writeJSON(w, 504, map[string]string{"error": "Upstream timeout: " + p.Name})
			return
		}
		reason := "connection error: " + err.Error()
		if !fromGroup {
			a.Breaker.RecordFailure(p.ID, scopePassthrough)
		}
		if fromGroup && h.reqModel != "" {
			a.Health.RecordFailure(p.ID, h.reqModel)
		}
		a.logRequest(h, p.Name, h.reqModel, 502, 0, 0, 0, 0, false, reason)
		writeJSON(w, 502, map[string]string{"error": reason})
		return
	}
	defer cancel()
	defer resp.Body.Close()
	if !fromGroup {
		if isBreakerFailure(resp.StatusCode) {
			a.Breaker.RecordFailure(p.ID, scopePassthrough)
		} else {
			a.Breaker.RecordSuccess(p.ID, scopePassthrough)
		}
	}
	if fromGroup && h.reqModel != "" {
		a.Health.RecordSuccess(p.ID, h.reqModel)
	}
	for k, vv := range resp.Header {
		lk := strings.ToLower(k)
		if lk == "transfer-encoding" || lk == "content-encoding" || lk == "content-length" {
			continue
		}
		for _, v := range vv {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	rw := redact.NewResponseRestoringWriter(w, h.redact, strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream"))
	defer func() {
		_ = rw.Flush()
		rw.FlushWriter()
	}()
	buf := make([]byte, 32*1024)
	statusOut := resp.StatusCode
	errMsg := ""
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := rw.Write(buf[:n]); werr != nil {
				errMsg = "client closed connection"
				statusOut = 499
				break
			}
			rw.FlushWriter()
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			if r.Context().Err() == context.Canceled {
				errMsg = "client closed connection"
				statusOut = 499
			} else {
				errMsg = "stream error: " + rerr.Error()
				statusOut = 502
			}
			break
		}
	}
	a.logRequest(h, p.Name, h.reqModel, statusOut, 0, 0, 0, 0, false, errMsg)
}

// forwardOnce 对单个 provider 发起请求。res 非空表示成功；cancelFn 需在
// resp.Body 读取完毕后调用（推迟取消，避免流式响应被提前中断）。
func (a *App) forwardOnce(h *handlerCtx, p *Provider, candBody map[string]interface{}, targetURL string, clientCtx context.Context, sem *Semaphore, target string) (res *http.Response, cancelFn context.CancelFunc, aborted bool, reason string, status int, timeoutErr bool) {
	if sem != nil {
		sem.Acquire()
		defer sem.Release()
	}

	ctx, cancel := context.WithCancel(clientCtx)

	var bodyReader io.Reader
	if (h.method == "POST" || h.method == "PUT") && candBody != nil {
		if buf, err := json.Marshal(candBody); err == nil {
			bodyReader = bytes.NewReader(buf)
		}
	}
	hdr := http.Header{}
	hdr.Set("Content-Type", "application/json")
	// We parse the upstream body (JSON or SSE) and may rewrite placeholders in
	// it, so ask for an uncompressed stream. Transparent HTTP decompression is
	// bypassed when the caller sets Accept-Encoding explicitly.
	hdr.Set("Accept-Encoding", "identity")
	// 级联场景：provider 未配置 apiKey 时透传客户端的虚拟密钥，
	// 让下一级 llmproxy 能鉴权。与 passthrough 分支保持一致。
	upstreamKey := p.APIKey
	if upstreamKey == "" {
		upstreamKey = h.apiKey
	}
	if upstreamKey != "" {
		if target == protoClaude {
			hdr.Set("x-api-key", upstreamKey)
			hdr.Set("Authorization", "Bearer "+upstreamKey)
		} else {
			hdr.Set("Authorization", "Bearer "+upstreamKey)
		}
	}
	if target == protoClaude {
		hdr.Set("anthropic-version", "2023-06-01")
		if h.anthropicBeta != "" {
			hdr.Set("anthropic-beta", h.anthropicBeta)
		}
	}
	if h.userAgent != "" {
		hdr.Set("User-Agent", h.userAgent)
	}
	if h.logDetail == "all" {
		h.proxyLog(a, logging.LevelInfo, "[API Proxy Request Headers] "+formatHeaders(hdr))
	}

	// 超时仅作用于响应头阶段；头部到达后取消计时器，流式阶段不设限。
	headersDone := make(chan struct{})
	timeoutErrState := false
	if p.Timeout > 0 {
		t := time.AfterFunc(p.Timeout, func() {
			select {
			case <-headersDone:
			default:
				timeoutErrState = true
				cancel()
			}
		})
		defer t.Stop()
	}

	resp, err := a.Client.Do(ctx, h.method, targetURL, hdr, bodyReader, 0)
	close(headersDone)
	if err != nil {
		cancel()
		if clientCtx.Err() == context.Canceled {
			return nil, nil, true, "", 0, false
		}
		if h.logBody && h.logDetail == "error" && (h.method == "POST" || h.method == "PUT") && candBody != nil {
			if b, merr := json.Marshal(candBody); merr == nil {
				h.proxyLog(a, logging.LevelInfo, "[API Proxy Request Body] "+string(b))
			}
		}
		if timeoutErrState {
			return nil, nil, false, "timeout after " + p.Timeout.String(), 504, true
		}
		return nil, nil, false, "connection error: " + err.Error(), 502, false
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if h.detailActiveFor(resp.StatusCode) {
			if h.logDetail == "error" {
				h.proxyLog(a, logging.LevelInfo, "[API Proxy Request Headers] "+formatHeaders(hdr))
				// error 模式 Request Body 事后补打（all 模式已在转发前打印，避免重复）
				if h.logBody && (h.method == "POST" || h.method == "PUT") && candBody != nil {
					if b, err := json.Marshal(candBody); err == nil {
						h.proxyLog(a, logging.LevelInfo, "[API Proxy Request Body] "+string(b))
					}
				}
			}
			h.proxyLog(a, logging.LevelInfo, "[API Proxy Response Headers] "+formatHeaders(resp.Header))
		}
		if h.logBody && h.detailActiveFor(resp.StatusCode) {
			bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
			if len(bodyBytes) > 0 {
				logged := RedactResponseText(h.redact, string(bodyBytes))
				h.proxyLog(a, logging.LevelInfo, "[API Proxy Response Body] "+logged)
			}
			io.Copy(io.Discard, resp.Body)
		} else {
			io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
		}
		resp.Body.Close()
		cancel()
		return nil, nil, false, "HTTP " + itoa(resp.StatusCode), resp.StatusCode, false
	}
	return resp, cancel, false, "", resp.StatusCode, false
}

// streamResponse 将成功上游响应回传给客户端，同时统计 usage 并写请求日志。
func (a *App) streamResponse(w http.ResponseWriter, r *http.Request, h *handlerCtx, p *Provider, resp *http.Response, stream bool) {
	for k, vv := range resp.Header {
		lk := strings.ToLower(k)
		if lk == "transfer-encoding" || lk == "content-encoding" || lk == "content-length" {
			continue
		}
		for _, v := range vv {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)

	rw := redact.NewResponseRestoringWriter(w, h.redact, stream)
	defer func() {
		_ = rw.Flush()
		rw.FlushWriter()
	}()

	detailActive := h.detailActiveFor(resp.StatusCode)
	if detailActive {
		h.proxyLog(a, logging.LevelInfo, "[API Proxy Response Headers] "+formatHeaders(resp.Header))
	}

	var parser UsageParser
	var body bytes.Buffer
	resModel := h.reqModel
	upstreamModel := ""
	var prompt, completion, cached int
	var statusOut = resp.StatusCode
	errMsg := ""

	if h.logBody && detailActive {
		h.proxyLog(a, logging.LevelInfo, "[API Proxy Complete] Status "+itoa(resp.StatusCode)+" ("+spanMs(h.start)+") -> "+p.Name)
	} else if h.logDetail != "off" {
		h.proxyLog(a, logging.LevelInfo, "[API Proxy Complete] Status "+itoa(resp.StatusCode)+" ("+spanMs(h.start)+") -> "+p.Name)
	}

	buf := make([]byte, 32*1024)
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			body.Write(buf[:n])
			if stream {
				parser.Push(string(buf[:n]))
				if h.firstTokenMS == 0 && parser.HasContent {
					h.firstTokenMS = int(time.Since(h.start).Milliseconds())
					if h.firstTokenMS < 1 {
						h.firstTokenMS = 1
					}
				}
			}
			if _, werr := rw.Write(buf[:n]); werr != nil {
				errMsg = "client closed connection"
				statusOut = 499
				break
			}
			rw.FlushWriter()
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			if r.Context().Err() == context.Canceled {
				errMsg = "client closed connection"
				statusOut = 499
			} else {
				errMsg = "stream error: " + err.Error()
				statusOut = 502
			}
			break
		}
	}
	resp.Body.Close()
	_ = rw.Flush()
	rw.FlushWriter()

	if errMsg == "" {
		if stream {
			upstreamModel = parser.Model
			if parser.Usage != nil {
				prompt = parser.Usage.PromptTokens
				completion = parser.Usage.CompletionTokens
				cached = parser.Usage.CachedTokens
			}
		} else {
			if usage, mm := parseUsageJSON(body.Bytes()); usage != nil {
				upstreamModel = mm
				prompt = usage.PromptTokens
				completion = usage.CompletionTokens
				cached = usage.CachedTokens
			}
		}
	}
	h.upstreamModel = upstreamModel

	if h.logBody && h.detailActiveFor(statusOut) && body.Len() > 0 {
		logged := RedactResponseText(h.redact, body.String())
		h.proxyLog(a, logging.LevelInfo, "[API Proxy Response Body] "+logged)
	}

	switch {
	case errMsg != "" && statusOut == 499:
		h.proxyLog(a, logging.LevelWarn, "[API Proxy Aborted] Client closed connection ("+spanMs(h.start)+")")
	case errMsg != "" && statusOut == 504:
		h.proxyLog(a, logging.LevelWarn, "[API Proxy Timeout] Upstream timeout ("+spanMs(h.start)+")")
	case errMsg != "":
		h.proxyLog(a, logging.LevelError, "[API Proxy Error] Forwarding failed: "+errMsg+" ("+spanMs(h.start)+")")
	}

	a.logRequest(h, p.Name, resModel, statusOut, prompt, completion, cached, prompt+completion, stream, errMsg)
}

// parseUsageJSON 从非流式响应 JSON 提取 usage 与 model，兼容 chat 与 responses 形态。
func parseUsageJSON(data []byte) (*Usage, string) {
	var obj struct {
		Model string `json:"model"`
		Usage *struct {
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
		} `json:"usage"`
	}
	if err := json.Unmarshal(data, &obj); err != nil {
		return nil, ""
	}
	if obj.Usage == nil {
		return nil, obj.Model
	}
	pt := obj.Usage.PromptTokens
	ct := obj.Usage.CompletionTokens
	if pt == 0 && obj.Usage.InputTokens > 0 {
		pt = obj.Usage.InputTokens
	}
	if ct == 0 && obj.Usage.OutputTokens > 0 {
		ct = obj.Usage.OutputTokens
	}
	u := &Usage{PromptTokens: pt, CompletionTokens: ct}
	switch {
	case obj.Usage.Details != nil && obj.Usage.Details.CachedTokens > 0:
		u.CachedTokens = obj.Usage.Details.CachedTokens
	case obj.Usage.InputDetails != nil && obj.Usage.InputDetails.CachedTokens > 0:
		u.CachedTokens = obj.Usage.InputDetails.CachedTokens
	case obj.Usage.CacheHitTokens > 0:
		u.CachedTokens = obj.Usage.CacheHitTokens
	case obj.Usage.CachedTokens > 0:
		u.CachedTokens = obj.Usage.CachedTokens
	}
	return u, obj.Model
}

func isStream(resp *http.Response) bool {
	return strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream")
}

// tokensPerSec computes output throughput over the generation window. Fast
// streams can finish within the same millisecond as the first token; clamp the
// window to 1ms so they still get a speed sample instead of being dropped.
func tokensPerSec(stream bool, completion, durMS, firstTokenMS int) float64 {
	if !stream || completion <= 0 || firstTokenMS <= 0 {
		return 0
	}
	genMS := durMS - firstTokenMS
	if genMS < 1 {
		genMS = 1
	}
	return math.Round(float64(completion)*1000/float64(genMS)*10) / 10
}

// logRequest 写入一条请求日志（持久化 + 有界裁剪）。
func (a *App) logRequest(h *handlerCtx, provider, model string, status int,
	prompt, completion, cached, total int, stream bool, errMsg string) {
	if a.ReqLog == nil {
		return
	}
	durMS := int(time.Since(h.start).Milliseconds())
	tps := tokensPerSec(stream, completion, durMS, h.firstTokenMS)
	rl := &logstore.RequestLog{
		ID:             ShortID(),
		Timestamp:      time.Now().UTC().Format("2006-01-02T15:04:05.000Z"),
		KeyName:        h.keyName,
		KeyID:          logging.MaskKey(h.apiKey),
		Model:          model,
		UpstreamModel:  h.upstreamModel,
		Provider:       provider,
		Path:           h.origPath,
		Method:         h.method,
		PromptTokens:   prompt,
		CompletionToks: completion,
		CachedTokens:   cached,
		TotalTokens:    total,
		Status:         status,
		DurationMS:     durMS,
		FirstTokenMS:   h.firstTokenMS,
		TokensPerSec:   tps,
		Stream:         stream,
		Error:          errMsg,
		RequestID:      h.requestID,
		HasDetail:      a.Logger.HasRelatedLogs(h.requestID),
	}
	_ = a.ReqLog.Insert(rl)
}

func writeJSON(w http.ResponseWriter, code int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func containsStr(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func ifAny(cond bool, ifTrue, ifFalse string) string {
	if cond {
		return ifTrue
	}
	return ifFalse
}

// detailActiveFor 判断当前日志级别是否需要为给定状态码输出请求/响应头细节。
// error 级别仅在状态码 >=400（上游报错）时输出，all 级别始终输出。
func (h *handlerCtx) detailActiveFor(status int) bool {
	return h.logDetail == "all" || (h.logDetail == "error" && status >= 400)
}

// formatHeaders 将 Header 拍平为 "K: V" 列表，跳过 set-cookie 并对
// Authorization 做脱敏，避免把上游密钥写入日志。
func formatHeaders(hdr http.Header) string {
	parts := []string{}
	for k, vv := range hdr {
		lk := strings.ToLower(k)
		if lk == "set-cookie" {
			continue
		}
		for _, v := range vv {
			if lk == "authorization" {
				parts = append(parts, k+": "+maskAuthHeader(v))
			} else {
				parts = append(parts, k+": "+v)
			}
		}
	}
	return strings.Join(parts, " | ")
}

// maskAuthHeader 对 Bearer 令牌做脱敏，保留前缀。
func maskAuthHeader(v string) string {
	if strings.HasPrefix(v, "Bearer ") {
		return "Bearer " + logging.MaskKey(strings.TrimPrefix(v, "Bearer "))
	}
	return logging.MaskKey(v)
}

func levelFor(timeout bool) string {
	if timeout {
		return logging.LevelWarn
	}
	return logging.LevelError
}

func itoa(n int) string { return fmt.Sprintf("%d", n) }

func spanMs(t time.Time) string { return fmt.Sprintf("%dms", time.Since(t).Milliseconds()) }
