// Portions of this file are derived from QuantumNous/new-api
// (https://github.com/QuantumNous/new-api), AGPL-3.0.
// Copyright (C) QuantumNous. Ported and adapted for llmproxy, 2026.

package convert

// ResponsesRequestToClaudeMessages 把 OpenAI Responses 请求经 Chat Completions
// 中转后转写为 Claude Messages 请求。
func ResponsesRequestToClaudeMessages(req *OpenAIResponsesRequest) (*ClaudeRequest, error) {
	chatReq, err := ResponsesRequestToChatCompletionsRequest(req)
	if err != nil {
		return nil, err
	}
	return OpenAIChatRequestToClaudeMessages(chatReq)
}

// ClaudeResponseToResponsesResponse 把 Claude 非流式响应经 Chat Completions
// 中转后转写为 OpenAI Responses 响应。
func ClaudeResponseToResponsesResponse(resp *ClaudeResponse) (*OpenAIResponsesResponse, *Usage, error) {
	chatResp := ResponseClaude2OpenAI(resp)
	converted, usage, err := ChatCompletionsResponseToResponsesResponse(chatResp, chatResp.Id)
	if err != nil {
		return nil, nil, err
	}
	return converted, usage, nil
}
