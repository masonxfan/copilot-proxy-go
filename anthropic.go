package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// ---------------------------------------------------------------------------
// Model name mapping
// ---------------------------------------------------------------------------

// modelMap converts Anthropic model names (and short aliases) to the names
// that the GitHub Copilot API understands.
var modelMap = map[string]string{
	// Versioned names.
	"claude-sonnet-4-20250514": "claude-sonnet-4",
	"claude-sonnet-4-20250715": "claude-sonnet-4.6",
	"claude-opus-4-20250514":   "claude-opus-4.6",
	"claude-opus-4-20260417":   "claude-opus-4.7",
	"claude-haiku-4-20250506":  "claude-haiku-4.5",
	// Short aliases.
	"claude-opus-4":    "claude-opus-4.7",
	"claude-sonnet-4-6": "claude-sonnet-4.6",
	"claude-sonnet-4":  "claude-sonnet-4",
	"claude-haiku-4":   "claude-haiku-4.5",
	"claude-haiku-4-5": "claude-haiku-4.5",
	"claude-opus-4-6":  "claude-opus-4.6",
	"claude-opus-4-7":  "claude-opus-4.7",
}

func mapModelName(name string) string {
	if mapped, ok := modelMap[name]; ok {
		return mapped
	}
	return name
}

// ---------------------------------------------------------------------------
// Anthropic request / response types
// ---------------------------------------------------------------------------

type anthropicContentBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Content   json.RawMessage `json:"content,omitempty"` // tool_result content
}

type anthropicMessage struct {
	Role    string                  `json:"role"`
	Content []anthropicContentBlock `json:"content"`
}

type anthropicTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema"`
}

type anthropicRequest struct {
	Model     string             `json:"model"`
	MaxTokens int                `json:"max_tokens,omitempty"`
	System    string             `json:"system,omitempty"`
	Messages  []anthropicMessage `json:"messages"`
	Tools     []anthropicTool    `json:"tools,omitempty"`
	Stream    bool               `json:"stream,omitempty"`
	// Pass-through params.
	Temperature      *float64 `json:"temperature,omitempty"`
	TopP             *float64 `json:"top_p,omitempty"`
	TopK             *int     `json:"top_k,omitempty"`
	StopSequences    []string `json:"stop_sequences,omitempty"`
}

// ---------------------------------------------------------------------------
// OpenAI types (subset used for conversion)
// ---------------------------------------------------------------------------

type oaiMessage struct {
	Role       string          `json:"role"`
	Content    interface{}     `json:"content,omitempty"` // string or []oaiContentPart
	ToolCalls  []oaiToolCall   `json:"tool_calls,omitempty"`
	ToolCallID string          `json:"tool_call_id,omitempty"`
	Name       string          `json:"name,omitempty"`
}

type oaiContentPart struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
}

type oaiToolCall struct {
	ID       string      `json:"id"`
	Type     string      `json:"type"`
	Function oaiFunction `json:"function"`
}

type oaiFunctionDef struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters"`
}

type oaiTool struct {
	Type     string         `json:"type"`
	Function oaiFunctionDef `json:"function"`
}

type oaiFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type oaiRequest struct {
	Model            string       `json:"model"`
	Messages         []oaiMessage `json:"messages"`
	MaxTokens        int          `json:"max_tokens,omitempty"`
	Temperature      *float64     `json:"temperature,omitempty"`
	TopP             *float64     `json:"top_p,omitempty"`
	Stop             []string     `json:"stop,omitempty"`
	Tools            []oaiTool    `json:"tools,omitempty"`
	ParallelToolCalls *bool       `json:"parallel_tool_calls,omitempty"`
	Stream           bool         `json:"stream"`
}

type oaiResponse struct {
	ID      string `json:"id"`
	Model   string `json:"model"`
	Choices []struct {
		Index        int        `json:"index"`
		Message      oaiMessage `json:"message"`
		FinishReason string     `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
	} `json:"usage"`
}

// ---------------------------------------------------------------------------
// Conversion: Anthropic request → OpenAI request
// ---------------------------------------------------------------------------

func anthropicToOAI(ar anthropicRequest) oaiRequest {
	var msgs []oaiMessage

	// System prompt.
	if ar.System != "" {
		msgs = append(msgs, oaiMessage{Role: "system", Content: ar.System})
	}

	for _, am := range ar.Messages {
		switch am.Role {
		case "user", "assistant":
			msgs = append(msgs, convertAnthropicMessage(am))
		}
	}

	// Tools.
	var tools []oaiTool
	for _, t := range ar.Tools {
		tools = append(tools, oaiTool{
			Type: "function",
			Function: oaiFunctionDef{
				Name:        t.Name,
				Description: t.Description,
				Parameters:  t.InputSchema,
			},
		})
	}

	f := false
	or := oaiRequest{
		Model:       mapModelName(ar.Model),
		Messages:    msgs,
		MaxTokens:   ar.MaxTokens,
		Temperature: ar.Temperature,
		TopP:        ar.TopP,
		Stop:        ar.StopSequences,
		Tools:       tools,
		Stream:      false, // we always call non-streaming upstream
	}
	if len(tools) > 0 {
		or.ParallelToolCalls = &f
	}
	return or
}

func convertAnthropicMessage(am anthropicMessage) oaiMessage {
	msg := oaiMessage{Role: am.Role}

	var textParts []string
	var toolCalls []oaiToolCall
	var toolResultParts []oaiContentPart // for role=="user" tool results

	for _, blk := range am.Content {
		switch blk.Type {
		case "text":
			textParts = append(textParts, blk.Text)
		case "tool_use":
			inputStr := "{}"
			if blk.Input != nil {
				inputStr = string(blk.Input)
			}
			toolCalls = append(toolCalls, oaiToolCall{
				ID:   blk.ID,
				Type: "function",
				Function: oaiFunction{
					Name:      blk.Name,
					Arguments: inputStr,
				},
			})
		case "tool_result":
			// Becomes a separate "tool" role message in the OpenAI format;
			// we embed it directly in this message's Content as text for simplicity,
			// but OpenAI requires role=tool messages. We handle below.
			_ = blk // handled separately
		}
	}

	// Build OpenAI message depending on content composition.
	if len(toolCalls) > 0 {
		// Assistant message with tool calls; text becomes content.
		if len(textParts) > 0 {
			msg.Content = strings.Join(textParts, "\n")
		}
		msg.ToolCalls = toolCalls
		return msg
	}

	_ = toolResultParts

	// Plain text or multi-part.
	if len(am.Content) == 1 && am.Content[0].Type == "text" {
		msg.Content = am.Content[0].Text
		return msg
	}

	var parts []oaiContentPart
	for _, blk := range am.Content {
		if blk.Type == "text" {
			parts = append(parts, oaiContentPart{Type: "text", Text: blk.Text})
		}
	}
	if len(parts) == 1 {
		msg.Content = parts[0].Text
	} else if len(parts) > 1 {
		msg.Content = parts
	}
	return msg
}

// expandToolResults rewrites messages so that tool_result blocks from the user
// become proper role=tool messages expected by OpenAI.
func expandToolResults(msgs []oaiMessage, original []anthropicMessage) []oaiMessage {
	result := make([]oaiMessage, 0, len(msgs))
	for i, am := range original {
		hasToolResult := false
		for _, blk := range am.Content {
			if blk.Type == "tool_result" {
				hasToolResult = true
				break
			}
		}
		if !hasToolResult {
			result = append(result, msgs[i])
			continue
		}
		// Build tool role messages for each tool_result block.
		for _, blk := range am.Content {
			if blk.Type != "tool_result" {
				continue
			}
			content := ""
			if blk.Content != nil {
				// Content may be a string or array of blocks.
				var s string
				if json.Unmarshal(blk.Content, &s) == nil {
					content = s
				} else {
					var blocks []anthropicContentBlock
					if json.Unmarshal(blk.Content, &blocks) == nil {
						var parts []string
						for _, b := range blocks {
							if b.Type == "text" {
								parts = append(parts, b.Text)
							}
						}
						content = strings.Join(parts, "\n")
					} else {
						content = string(blk.Content)
					}
				}
			}
			result = append(result, oaiMessage{
				Role:       "tool",
				ToolCallID: blk.ToolUseID,
				Content:    content,
			})
		}
	}
	return result
}

// ---------------------------------------------------------------------------
// Conversion: OpenAI response → Anthropic response
// ---------------------------------------------------------------------------

type anthropicResponse struct {
	ID           string                  `json:"id"`
	Type         string                  `json:"type"`
	Role         string                  `json:"role"`
	Model        string                  `json:"model"`
	Content      []anthropicContentBlock `json:"content"`
	StopReason   string                  `json:"stop_reason"`
	StopSequence *string                 `json:"stop_sequence"`
	Usage        anthropicUsage          `json:"usage"`
}

type anthropicUsage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
}

func oaiToAnthropic(or oaiResponse, requestModel string) anthropicResponse {
	ar := anthropicResponse{
		ID:    or.ID,
		Type:  "message",
		Role:  "assistant",
		Model: requestModel,
	}

	if or.Usage != nil {
		ar.Usage = anthropicUsage{
			InputTokens:  or.Usage.PromptTokens,
			OutputTokens: or.Usage.CompletionTokens,
		}
	}

	if len(or.Choices) == 0 {
		ar.StopReason = "end_turn"
		return ar
	}

	// Merge all choices into content blocks (usually just one choice).
	for _, ch := range or.Choices {
		msg := ch.Message
		if s, ok := msg.Content.(string); ok && s != "" {
			ar.Content = append(ar.Content, anthropicContentBlock{Type: "text", Text: s})
		}
		for _, tc := range msg.ToolCalls {
			var inputRaw json.RawMessage = json.RawMessage(tc.Function.Arguments)
			ar.Content = append(ar.Content, anthropicContentBlock{
				Type:  "tool_use",
				ID:    tc.ID,
				Name:  tc.Function.Name,
				Input: inputRaw,
			})
		}
		// Map finish_reason.
		switch ch.FinishReason {
		case "stop":
			ar.StopReason = "end_turn"
		case "tool_calls":
			ar.StopReason = "tool_use"
		case "length":
			ar.StopReason = "max_tokens"
		default:
			ar.StopReason = "end_turn"
		}
	}

	if len(ar.Content) == 0 {
		ar.Content = []anthropicContentBlock{}
	}
	return ar
}

// ---------------------------------------------------------------------------
// Anthropic SSE streaming helpers
// ---------------------------------------------------------------------------

func emitSSE(w io.Writer, event, data string) {
	fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data)
}

func emitJSON(w io.Writer, event string, v interface{}) {
	b, _ := json.Marshal(v)
	emitSSE(w, event, string(b))
}

func streamAnthropicResponse(w http.ResponseWriter, ar anthropicResponse) {
	flusher, canFlush := w.(http.Flusher)
	flush := func() {
		if canFlush {
			flusher.Flush()
		}
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	// message_start
	emitJSON(w, "message_start", map[string]interface{}{
		"type": "message_start",
		"message": map[string]interface{}{
			"id":    ar.ID,
			"type":  "message",
			"role":  "assistant",
			"model": ar.Model,
			"usage": ar.Usage,
		},
	})
	flush()

	for i, blk := range ar.Content {
		// content_block_start
		emitJSON(w, "content_block_start", map[string]interface{}{
			"type":  "content_block_start",
			"index": i,
			"content_block": func() interface{} {
				if blk.Type == "tool_use" {
					return map[string]interface{}{
						"type": "tool_use",
						"id":   blk.ID,
						"name": blk.Name,
					}
				}
				return map[string]interface{}{"type": "text", "text": ""}
			}(),
		})
		flush()

		// content_block_delta
		if blk.Type == "text" {
			emitJSON(w, "content_block_delta", map[string]interface{}{
				"type":  "content_block_delta",
				"index": i,
				"delta": map[string]interface{}{"type": "text_delta", "text": blk.Text},
			})
		} else if blk.Type == "tool_use" {
			inputStr := "{}"
			if blk.Input != nil {
				inputStr = string(blk.Input)
			}
			emitJSON(w, "content_block_delta", map[string]interface{}{
				"type":  "content_block_delta",
				"index": i,
				"delta": map[string]interface{}{"type": "input_json_delta", "partial_json": inputStr},
			})
		}
		flush()

		// content_block_stop
		emitJSON(w, "content_block_stop", map[string]interface{}{
			"type":  "content_block_stop",
			"index": i,
		})
		flush()
	}

	// message_delta
	emitJSON(w, "message_delta", map[string]interface{}{
		"type": "message_delta",
		"delta": map[string]interface{}{
			"stop_reason":   ar.StopReason,
			"stop_sequence": ar.StopSequence,
		},
		"usage": map[string]interface{}{"output_tokens": ar.Usage.OutputTokens},
	})
	flush()

	// message_stop
	emitJSON(w, "message_stop", map[string]interface{}{"type": "message_stop"})
	flush()
}

// ---------------------------------------------------------------------------
// Handler
// ---------------------------------------------------------------------------

func makeAnthropicHandler(tm *TokenManager, tracker *UsageTracker) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "reading request body: "+err.Error(), http.StatusBadRequest)
			return
		}
		r.Body.Close()

		var ar anthropicRequest
		if err := json.Unmarshal(body, &ar); err != nil {
			http.Error(w, "parsing Anthropic request: "+err.Error(), http.StatusBadRequest)
			return
		}

		wantStream := ar.Stream

		// Convert to OpenAI (always non-streaming upstream).
		oaiReq := anthropicToOAI(ar)
		oaiReq.Stream = false

		// Rebuild messages with tool_results expanded.
		// First pass: build base OAI messages without tool_results.
		// Then expand using the original Anthropic messages.
		expanded := expandToolResults(oaiReq.Messages, ar.Messages)
		// Recalculate: system is index 0 if present; re-inject.
		if ar.System != "" && len(expanded) > 0 {
			// expandToolResults operates on post-system messages, so prepend.
			expanded = append([]oaiMessage{{Role: "system", Content: ar.System}}, expanded...)
		}
		oaiReq.Messages = expanded

		oaiBody, err := json.Marshal(oaiReq)
		if err != nil {
			http.Error(w, "marshalling upstream request: "+err.Error(), http.StatusInternalServerError)
			return
		}

		token, err := tm.Token()
		if err != nil {
			logger.Printf("token error: %v", err)
			http.Error(w, "failed to obtain Copilot token", http.StatusServiceUnavailable)
			return
		}

		upstream, err := http.NewRequest(http.MethodPost, copilotChatURL, bytes.NewReader(oaiBody))
		if err != nil {
			http.Error(w, "creating upstream request: "+err.Error(), http.StatusInternalServerError)
			return
		}
		upstream.Header.Set("Authorization", "Bearer "+token)
		upstream.Header.Set("Content-Type", "application/json")
		upstream.Header.Set("Editor-Version", editorVersion)
		upstream.Header.Set("User-Agent", copilotUA)
		upstream.Header.Set("Copilot-Integration-Id", "vscode-chat")

		client := &http.Client{Timeout: 120 * time.Second}
		resp, err := client.Do(upstream)
		if err != nil {
			logger.Printf("upstream request error: %v", err)
			http.Error(w, "upstream error: "+err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()

		respBody, err := io.ReadAll(resp.Body)
		if err != nil {
			logger.Printf("reading upstream response: %v", err)
			http.Error(w, "reading upstream response", http.StatusBadGateway)
			return
		}

		if resp.StatusCode != http.StatusOK {
			logger.Printf("upstream returned %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(resp.StatusCode)
			w.Write(respBody)
			return
		}

		var oaiResp oaiResponse
		if err := json.Unmarshal(respBody, &oaiResp); err != nil {
			logger.Printf("parsing upstream response: %v", err)
			http.Error(w, "parsing upstream response: "+err.Error(), http.StatusBadGateway)
			return
		}

		anthropicResp := oaiToAnthropic(oaiResp, ar.Model)

		// Track usage.
		if anthropicResp.Usage.InputTokens > 0 || anthropicResp.Usage.OutputTokens > 0 {
			if err := tracker.Record(ar.Model, anthropicResp.Usage.InputTokens, anthropicResp.Usage.OutputTokens); err != nil {
				logger.Printf("usage record error: %v", err)
			}
		}

		if wantStream {
			streamAnthropicResponse(w, anthropicResp)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(anthropicResp)
	}
}
