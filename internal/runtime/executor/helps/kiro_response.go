package helps

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
)

// KiroUpstreamError is an error reported inside a Kiro event stream.
type KiroUpstreamError struct {
	// Status is the HTTP status that best represents the failure.
	Status int
	// Type is the AWS exception type.
	Type string
	// Message is the upstream message.
	Message string
}

func (e *KiroUpstreamError) Error() string {
	return fmt.Sprintf("kiro upstream %s: %s", e.Type, e.Message)
}

// KiroExceptionStatus maps an AWS exception type to an HTTP status code.
func KiroExceptionStatus(exceptionType string) int {
	t := strings.ToLower(exceptionType)
	switch {
	case strings.Contains(t, "throttl"), strings.Contains(t, "quota"), strings.Contains(t, "limit"):
		return http.StatusTooManyRequests
	case strings.Contains(t, "accessdenied"), strings.Contains(t, "unauthorized"), strings.Contains(t, "expired"):
		return http.StatusForbidden
	case strings.Contains(t, "validation"), strings.Contains(t, "badrequest"), strings.Contains(t, "contenttoolong"):
		return http.StatusBadRequest
	default:
		return http.StatusBadGateway
	}
}

type kiroBlock struct {
	kind      string // "text", "thinking" or "tool_use"
	text      strings.Builder
	signature string
	toolID    string
	toolName  string
	sawInput  bool
}

// KiroClaudeConverter converts Kiro events into Claude Messages SSE events
// and keeps an aggregated Claude message for non-streaming responses.
type KiroClaudeConverter struct {
	model         string
	messageID     string
	contextLength int

	started      bool
	finished     bool
	open         *kiroBlock
	blocks       []*kiroBlock
	sawToolUse   bool
	outputChars  int
	inputTokens  int64
	contextUsage float64
}

// NewKiroClaudeConverter creates a converter for one upstream response.
// contextLength is the model input window used to estimate input tokens from
// Kiro's contextUsagePercentage.
func NewKiroClaudeConverter(model string, contextLength int) *KiroClaudeConverter {
	return &KiroClaudeConverter{
		model:         model,
		messageID:     "msg_" + strings.ReplaceAll(uuid.NewString(), "-", ""),
		contextLength: contextLength,
	}
}

// SetInputTokenEstimate seeds the input token count used when Kiro does not
// report context usage.
func (c *KiroClaudeConverter) SetInputTokenEstimate(tokens int64) {
	if tokens > 0 && c.inputTokens == 0 {
		c.inputTokens = tokens
	}
}

// Handle consumes one Kiro event and returns zero or more Claude SSE events.
func (c *KiroClaudeConverter) Handle(ev KiroEvent) ([][]byte, error) {
	if ev.MessageType == "exception" || ev.MessageType == "error" {
		msg := ojson.GetBytes(ev.Payload, "message").String()
		if msg == "" {
			msg = strings.TrimSpace(string(ev.Payload))
		}
		return nil, &KiroUpstreamError{Status: KiroExceptionStatus(ev.EventType), Type: ev.EventType, Message: msg}
	}
	payload := ojson.ParseBytes(ev.Payload)
	var out [][]byte
	out = c.ensureStarted(out)
	switch ev.EventType {
	case "assistantResponseEvent":
		if text := payload.Get("content").String(); text != "" {
			out = c.openBlock(out, "text", "", "")
			c.open.text.WriteString(text)
			c.outputChars += len(text)
			out = append(out, c.delta(`{"type":"text_delta"}`, "text", text))
		}
	case "reasoningContentEvent":
		if text := payload.Get("text").String(); text != "" {
			out = c.openBlock(out, "thinking", "", "")
			c.open.text.WriteString(text)
			c.outputChars += len(text)
			out = append(out, c.delta(`{"type":"thinking_delta"}`, "thinking", text))
		}
		if sig := payload.Get("signature").String(); sig != "" {
			out = c.openBlock(out, "thinking", "", "")
			c.open.signature += sig
			out = append(out, c.delta(`{"type":"signature_delta"}`, "signature", sig))
		}
	case "toolUseEvent":
		id := payload.Get("toolUseId").String()
		name := payload.Get("name").String()
		if id != "" {
			out = c.openBlock(out, "tool_use", id, name)
		}
		if c.open != nil && c.open.kind == "tool_use" {
			input := payload.Get("input")
			chunk := input.String()
			if input.IsObject() {
				chunk = input.Raw
			}
			if chunk != "" {
				c.open.sawInput = true
				c.open.text.WriteString(chunk)
				c.outputChars += len(chunk)
				out = append(out, c.delta(`{"type":"input_json_delta"}`, "partial_json", chunk))
			}
			if payload.Get("stop").Bool() {
				out = c.closeBlock(out)
			}
		}
	case "contextUsageEvent":
		c.contextUsage = payload.Get("contextUsagePercentage").Float()
		if c.contextLength > 0 && c.contextUsage > 0 {
			c.inputTokens = int64(c.contextUsage / 100 * float64(c.contextLength))
		}
	}
	return out, nil
}

// Finish closes the message and returns the trailing SSE events.
func (c *KiroClaudeConverter) Finish() [][]byte {
	if c.finished {
		return nil
	}
	var out [][]byte
	out = c.ensureStarted(out)
	out = c.closeBlock(out)
	c.finished = true
	delta := ojson.NewDocString(`{"type":"message_delta","delta":{"stop_sequence":null}}`)
	_ = delta.Set("delta.stop_reason", c.stopReason())
	_ = delta.Set("usage.input_tokens", c.inputTokens)
	_ = delta.Set("usage.output_tokens", c.outputTokens())
	out = append(out, kiroSSE("message_delta", delta.Bytes()))
	out = append(out, kiroSSE("message_stop", []byte(`{"type":"message_stop"}`)))
	return out
}

// Message returns the aggregated Claude message JSON. Call after Finish.
func (c *KiroClaudeConverter) Message() []byte {
	doc := ojson.NewDocString(`{"type":"message","role":"assistant","content":[],"stop_sequence":null}`)
	_ = doc.Set("id", c.messageID)
	_ = doc.Set("model", c.model)
	for _, b := range c.blocks {
		item := ojson.NewDocString(`{}`)
		_ = item.Set("type", b.kind)
		switch b.kind {
		case "text":
			_ = item.Set("text", b.text.String())
		case "thinking":
			_ = item.Set("thinking", b.text.String())
			_ = item.Set("signature", b.signature)
		case "tool_use":
			_ = item.Set("id", b.toolID)
			_ = item.Set("name", b.toolName)
			input := strings.TrimSpace(b.text.String())
			if input == "" || !ojson.Valid(input) {
				input = "{}"
			}
			_ = item.SetRaw("input", input)
		}
		_ = doc.SetRawBytes("content.-1", item.Bytes())
	}
	_ = doc.Set("stop_reason", c.stopReason())
	_ = doc.Set("usage.input_tokens", c.inputTokens)
	_ = doc.Set("usage.output_tokens", c.outputTokens())
	return doc.Bytes()
}

// HasContent reports whether any content block was produced.
func (c *KiroClaudeConverter) HasContent() bool { return len(c.blocks) > 0 }

func (c *KiroClaudeConverter) stopReason() string {
	if c.sawToolUse {
		return "tool_use"
	}
	return "end_turn"
}

// outputTokens estimates output tokens because Kiro reports credits only.
func (c *KiroClaudeConverter) outputTokens() int64 {
	if c.outputChars == 0 {
		return 0
	}
	return int64(c.outputChars/4) + 1
}

func (c *KiroClaudeConverter) ensureStarted(out [][]byte) [][]byte {
	if c.started {
		return out
	}
	c.started = true
	start := ojson.NewDocString(`{"type":"message_start","message":{"type":"message","role":"assistant","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":0,"output_tokens":0}}}`)
	_ = start.Set("message.id", c.messageID)
	_ = start.Set("message.model", c.model)
	if c.inputTokens > 0 {
		_ = start.Set("message.usage.input_tokens", c.inputTokens)
	}
	return append(out, kiroSSE("message_start", start.Bytes()))
}

// openBlock makes sure a block of the requested kind (and tool id) is open.
func (c *KiroClaudeConverter) openBlock(out [][]byte, kind, toolID, toolName string) [][]byte {
	if c.open != nil && c.open.kind == kind && (kind != "tool_use" || c.open.toolID == toolID) {
		return out
	}
	out = c.closeBlock(out)
	b := &kiroBlock{kind: kind, toolID: toolID, toolName: toolName}
	c.blocks = append(c.blocks, b)
	c.open = b
	start := ojson.NewDocString(`{"type":"content_block_start"}`)
	_ = start.Set("index", len(c.blocks)-1)
	switch kind {
	case "text":
		_ = start.SetRaw("content_block", `{"type":"text","text":""}`)
	case "thinking":
		_ = start.SetRaw("content_block", `{"type":"thinking","thinking":"","signature":""}`)
	case "tool_use":
		c.sawToolUse = true
		_ = start.SetRaw("content_block", `{"type":"tool_use","input":{}}`)
		_ = start.Set("content_block.id", toolID)
		_ = start.Set("content_block.name", toolName)
	}
	return append(out, kiroSSE("content_block_start", start.Bytes()))
}

func (c *KiroClaudeConverter) closeBlock(out [][]byte) [][]byte {
	if c.open == nil {
		return out
	}
	if c.open.kind == "tool_use" && !c.open.sawInput {
		c.open.sawInput = true
		c.open.text.WriteString("{}")
		out = append(out, c.delta(`{"type":"input_json_delta"}`, "partial_json", "{}"))
	}
	stop := ojson.NewDocString(`{"type":"content_block_stop"}`)
	_ = stop.Set("index", len(c.blocks)-1)
	c.open = nil
	return append(out, kiroSSE("content_block_stop", stop.Bytes()))
}

func (c *KiroClaudeConverter) delta(deltaTemplate, field, value string) []byte {
	doc := ojson.NewDocString(`{"type":"content_block_delta"}`)
	_ = doc.Set("index", len(c.blocks)-1)
	_ = doc.SetRaw("delta", deltaTemplate)
	_ = doc.Set("delta."+field, value)
	return kiroSSE("content_block_delta", doc.Bytes())
}

func kiroSSE(event string, data []byte) []byte {
	buf := make([]byte, 0, len(event)+len(data)+16)
	buf = append(buf, "event: "...)
	buf = append(buf, event...)
	buf = append(buf, "\ndata: "...)
	buf = append(buf, data...)
	buf = append(buf, "\n\n"...)
	return buf
}
