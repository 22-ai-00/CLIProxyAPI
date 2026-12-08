package helps

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
)

// TraexUpstreamError represents an error event returned inside a TRAE SSE stream.
type TraexUpstreamError struct {
	Status  int
	Code    int64
	Message string
	Detail  string
}

func (e *TraexUpstreamError) Error() string {
	if e.Code != 0 && e.Message != "" {
		return fmt.Sprintf("traex upstream error (%d): %s", e.Code, e.Message)
	}
	if e.Message != "" {
		return fmt.Sprintf("traex upstream error: %s", e.Message)
	}
	if e.Detail != "" {
		return fmt.Sprintf("traex upstream error: %s", e.Detail)
	}
	return fmt.Sprintf("traex upstream error (status %d)", e.Status)
}

// TraexErrorStatus maps a TRAE error code and message to an HTTP status code.
func TraexErrorStatus(code int64, message, detail string) int {
	combined := strings.ToLower(message + " " + detail)
	switch code {
	case 1001:
		return http.StatusUnauthorized
	case 4050:
		return http.StatusTooManyRequests
	case 4001, 4027:
		return http.StatusBadRequest
	}
	switch {
	case strings.Contains(combined, "errnoauth"),
		strings.Contains(combined, "failed to authenticate"),
		strings.Contains(combined, "no valid credentials"),
		strings.Contains(combined, "unauthorized"),
		strings.Contains(combined, "token expired"),
		strings.Contains(combined, "invalid token"):
		return http.StatusUnauthorized
	case strings.Contains(combined, "queue is full"),
		strings.Contains(combined, "too many requests"),
		strings.Contains(combined, "rate limit"),
		strings.Contains(combined, "quota"),
		strings.Contains(combined, "usage has reached"),
		strings.Contains(combined, "usage exhausted"):
		return http.StatusTooManyRequests
	case strings.Contains(combined, "param is invalid"),
		strings.Contains(combined, "errparaminvalid"),
		strings.Contains(combined, "invalid_function_parameters"),
		strings.Contains(combined, "context length"),
		strings.Contains(combined, "context window"),
		strings.Contains(combined, "prompt is too long"),
		strings.Contains(combined, "sensitive content"),
		strings.Contains(combined, "sensitive words"),
		strings.Contains(combined, "community guidelines"):
		return http.StatusBadRequest
	default:
		return http.StatusBadGateway
	}
}

type traexToolCallAcc struct {
	index     int
	id        string
	typ       string
	name      string
	arguments strings.Builder
}

type traexUsage struct {
	seen            bool
	promptTokens    int64
	completionToken int64
	totalTokens     int64
	cacheRead       int64
	cacheWrite      int64
	reasoningTokens int64
}

// TraexOpenAIConverter converts TRAE llm_raw_chat SSE events into OpenAI Chat
// Completions streaming chunks (`data: {...}`) and aggregates the final
// non-streaming `chat.completion` JSON payload.
type TraexOpenAIConverter struct {
	model   string
	id      string
	created int64

	sentRole     bool
	sawDone      bool
	finished     bool
	finishReason string

	content   strings.Builder
	reasoning strings.Builder
	toolCalls map[int]*traexToolCallAcc
	usage     traexUsage
}

// NewTraexOpenAIConverter creates a converter for one upstream llm_raw_chat stream.
func NewTraexOpenAIConverter(model string) *TraexOpenAIConverter {
	return &TraexOpenAIConverter{
		model:     model,
		id:        "chatcmpl-" + strings.ReplaceAll(uuid.NewString(), "-", ""),
		created:   time.Now().Unix(),
		toolCalls: make(map[int]*traexToolCallAcc),
	}
}

// Handle consumes one TRAE SSE event and returns zero or more OpenAI SSE
// payloads (each formatted as raw JSON chunk bytes, or `[DONE]`).
func (c *TraexOpenAIConverter) Handle(ev TraexSSEEvent) ([][]byte, error) {
	eventType := strings.ToLower(strings.TrimSpace(ev.Event))
	switch eventType {
	case "output", "":
		if len(ev.Data) == 0 {
			return nil, nil
		}
		return c.handleOutput(ev.Data), nil

	case "thought":
		if len(ev.Data) == 0 {
			return nil, nil
		}
		return c.handleThought(ev.Data), nil

	case "token_usage":
		if len(ev.Data) > 0 {
			c.handleTokenUsage(ev.Data)
		}
		return nil, nil

	case "done":
		c.sawDone = true
		if len(ev.Data) > 0 {
			root := ojson.ParseBytes(ev.Data)
			if fr := strings.TrimSpace(root.Get("finish_reason").String()); fr != "" {
				c.finishReason = fr
			}
		}
		return c.finalize(), nil

	case "error":
		return nil, parseTraexErrorEvent(ev.Data)

	case "sensitive content", "content_security":
		msg := strings.TrimSpace(string(ev.Data))
		if msg == "" {
			msg = "content blocked by security policy"
		}
		return nil, &TraexUpstreamError{
			Status:  http.StatusBadRequest,
			Message: msg,
		}

	case "metadata", "timing_cost", "progress_notice", "queue_begin", "request_wait_in_queue", "queue_end", "extra_info", "tob_quota_alert":
		return nil, nil

	default:
		return nil, nil
	}
}

// Finish finalizes the stream when the upstream reader hits EOF. If the upstream
// closed cleanly without content and without a done event, it returns an error.
func (c *TraexOpenAIConverter) Finish() ([][]byte, error) {
	if c.finished {
		return nil, nil
	}
	if !c.sawDone && !c.HasOutput() {
		return nil, &TraexUpstreamError{
			Status:  http.StatusBadGateway,
			Message: "traex upstream returned empty stream",
		}
	}
	return c.finalize(), nil
}

// HasOutput reports whether any text, reasoning, or tool call output was received.
func (c *TraexOpenAIConverter) HasOutput() bool {
	return c.content.Len() > 0 || c.reasoning.Len() > 0 || len(c.toolCalls) > 0
}

// Message builds the aggregated OpenAI Chat Completions JSON response. Call after Finish.
func (c *TraexOpenAIConverter) Message() []byte {
	doc := ojson.NewDocString(`{"object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant"},"finish_reason":"stop"}]}`)
	_ = doc.Set("id", c.id)
	_ = doc.Set("created", c.created)
	_ = doc.Set("model", c.model)

	if c.content.Len() > 0 {
		_ = doc.Set("choices.0.message.content", c.content.String())
	} else if len(c.toolCalls) > 0 {
		_ = doc.SetRaw("choices.0.message.content", "null")
	} else {
		_ = doc.Set("choices.0.message.content", "")
	}

	if c.reasoning.Len() > 0 {
		_ = doc.Set("choices.0.message.reasoning_content", c.reasoning.String())
	}

	if len(c.toolCalls) > 0 {
		indices := make([]int, 0, len(c.toolCalls))
		for idx := range c.toolCalls {
			indices = append(indices, idx)
		}
		sort.Ints(indices)
		for _, idx := range indices {
			tc := c.toolCalls[idx]
			item := ojson.NewDocString(`{"type":"function","function":{}}`)
			id := tc.id
			if id == "" {
				id = fmt.Sprintf("call_%d", idx)
			}
			typ := tc.typ
			if typ == "" {
				typ = "function"
			}
			args := tc.arguments.String()
			if strings.TrimSpace(args) == "" {
				args = "{}"
			}
			_ = item.Set("id", id)
			_ = item.Set("type", typ)
			_ = item.Set("function.name", tc.name)
			_ = item.Set("function.arguments", args)
			_ = doc.SetRawBytes("choices.0.message.tool_calls.-1", item.Bytes())
		}
	}

	_ = doc.Set("choices.0.finish_reason", c.resolvedFinishReason())

	if c.usage.seen {
		usageDoc := c.buildUsageDoc()
		_ = doc.SetRawBytes("usage", usageDoc.Bytes())
	} else {
		_ = doc.SetRaw("usage", `{"prompt_tokens":0,"completion_tokens":0,"total_tokens":0}`)
	}

	return doc.Bytes()
}

func (c *TraexOpenAIConverter) handleOutput(data []byte) [][]byte {
	root := ojson.ParseBytes(data)
	if !root.IsObject() {
		return nil
	}
	textDelta := root.Get("response").String()
	reasoningDelta := root.Get("reasoning_content").String()
	rawToolCalls := root.Get("tool_calls")

	hasToolCalls := rawToolCalls.Exists() && rawToolCalls.IsArray() && len(rawToolCalls.Array()) > 0
	if textDelta == "" && reasoningDelta == "" && !hasToolCalls {
		return nil
	}

	chunk := c.newChunkDoc()
	if reasoningDelta != "" {
		c.reasoning.WriteString(reasoningDelta)
		_ = chunk.Set("choices.0.delta.reasoning_content", reasoningDelta)
	}
	if textDelta != "" {
		c.content.WriteString(textDelta)
		_ = chunk.Set("choices.0.delta.content", textDelta)
	}
	emitted := 0
	if hasToolCalls {
		for pos, tc := range rawToolCalls.Array() {
			if !tc.IsObject() {
				continue
			}
			idx := pos
			if idxVal := tc.Get("index"); idxVal.Exists() && idxVal.Type == ojson.Number {
				idx = int(idxVal.Int())
			}

			id := strings.TrimSpace(tc.Get("id").String())
			typ := strings.TrimSpace(tc.Get("type").String())
			fn := tc.Get("function_call")
			if !fn.Exists() || !fn.IsObject() {
				fn = tc.Get("function")
			}
			name := strings.TrimSpace(fn.Get("name").String())
			args := fn.Get("arguments").String()
			if args == "" {
				args = fn.Get("partial_arguments").String()
			}

			acc, exists := c.toolCalls[idx]
			if !exists {
				if id == "" && name == "" && args == "" {
					continue
				}
				acc = &traexToolCallAcc{index: idx}
				c.toolCalls[idx] = acc
			}

			deltaTC := ojson.NewDocString(`{"function":{}}`)
			_ = deltaTC.Set("index", idx)
			emittedMeta := false
			emittedArgs := false

			if id != "" && acc.id == "" {
				acc.id = id
				_ = deltaTC.Set("id", id)
				emittedMeta = true
			}
			if acc.typ == "" {
				resolvedType := typ
				if resolvedType == "" {
					resolvedType = "function"
				}
				acc.typ = resolvedType
				_ = deltaTC.Set("type", resolvedType)
				emittedMeta = true
			}
			if name != "" {
				switch {
				case acc.name == "":
					acc.name = name
					_ = deltaTC.Set("function.name", name)
					emittedMeta = true
				case name == acc.name:
					// Upstream repeated the identical function name on a continuation chunk; omit.
				case strings.HasPrefix(name, acc.name):
					suffix := strings.TrimPrefix(name, acc.name)
					acc.name = name
					_ = deltaTC.Set("function.name", suffix)
					emittedMeta = true
				default:
					acc.name += name
					_ = deltaTC.Set("function.name", name)
					emittedMeta = true
				}
			}
			if args != "" {
				acc.arguments.WriteString(args)
				_ = deltaTC.Set("function.arguments", args)
				emittedArgs = true
			} else if emittedMeta {
				_ = deltaTC.Set("function.arguments", "")
			}

			if !emittedMeta && !emittedArgs {
				continue
			}

			_ = chunk.SetRawBytes("choices.0.delta.tool_calls.-1", deltaTC.Bytes())
			emitted++
		}
	}
	if emitted == 0 && textDelta == "" && reasoningDelta == "" {
		return nil
	}
	if !c.sentRole {
		_ = chunk.Set("choices.0.delta.role", "assistant")
		c.sentRole = true
	}

	return [][]byte{chunk.Bytes()}
}

func (c *TraexOpenAIConverter) handleThought(data []byte) [][]byte {
	root := ojson.ParseBytes(data)
	var text string
	if root.IsObject() {
		for _, key := range []string{"thought", "reasoning_content", "content", "response"} {
			if v := root.Get(key); v.Exists() && v.Type == ojson.String && v.String() != "" {
				text = v.String()
				break
			}
		}
	}
	if text == "" || strings.EqualFold(strings.TrimSpace(text), "sensitive content") {
		return nil
	}
	chunk := c.newChunkDoc()
	if !c.sentRole {
		_ = chunk.Set("choices.0.delta.role", "assistant")
		c.sentRole = true
	}
	c.reasoning.WriteString(text)
	_ = chunk.Set("choices.0.delta.reasoning_content", text)
	return [][]byte{chunk.Bytes()}
}

func (c *TraexOpenAIConverter) handleTokenUsage(data []byte) {
	root := ojson.ParseBytes(data)
	if !root.IsObject() {
		return
	}
	c.usage.seen = true
	if v := root.Get("prompt_tokens").Int(); v > 0 {
		c.usage.promptTokens = v
	}
	if v := root.Get("completion_tokens").Int(); v > 0 {
		c.usage.completionToken = v
	}
	if v := root.Get("total_tokens").Int(); v > 0 {
		c.usage.totalTokens = v
	}
	if v := root.Get("cache_read_input_tokens").Int(); v > 0 {
		c.usage.cacheRead = v
	}
	if v := root.Get("cache_creation_input_tokens").Int(); v > 0 {
		c.usage.cacheWrite = v
	}
	if v := root.Get("reasoning_tokens").Int(); v > 0 {
		c.usage.reasoningTokens = v
	}
	if c.usage.totalTokens == 0 && (c.usage.promptTokens > 0 || c.usage.completionToken > 0) {
		c.usage.totalTokens = c.usage.promptTokens + c.usage.completionToken
	}
}

func (c *TraexOpenAIConverter) finalize() [][]byte {
	if c.finished {
		return nil
	}
	c.finished = true

	var out [][]byte
	if !c.sentRole {
		roleChunk := c.newChunkDoc()
		_ = roleChunk.Set("choices.0.delta.role", "assistant")
		_ = roleChunk.Set("choices.0.delta.content", "")
		c.sentRole = true
		out = append(out, roleChunk.Bytes())
	}

	finishChunk := c.newChunkDoc()
	_ = finishChunk.Set("choices.0.finish_reason", c.resolvedFinishReason())
	if c.usage.seen {
		usageDoc := c.buildUsageDoc()
		_ = finishChunk.SetRawBytes("usage", usageDoc.Bytes())
	}
	out = append(out, finishChunk.Bytes())
	out = append(out, []byte("[DONE]"))
	return out
}

func (c *TraexOpenAIConverter) resolvedFinishReason() string {
	fr := strings.ToLower(strings.TrimSpace(c.finishReason))
	switch fr {
	case "stop", "length", "tool_calls", "content_filter":
		return fr
	case "max_tokens":
		return "length"
	case "tool_use", "function_call":
		return "tool_calls"
	}
	if len(c.toolCalls) > 0 {
		return "tool_calls"
	}
	return "stop"
}

func (c *TraexOpenAIConverter) newChunkDoc() *ojson.Doc {
	doc := ojson.NewDocString(`{"object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":null}]}`)
	_ = doc.Set("id", c.id)
	_ = doc.Set("created", c.created)
	_ = doc.Set("model", c.model)
	return doc
}

func (c *TraexOpenAIConverter) buildUsageDoc() *ojson.Doc {
	doc := ojson.NewDocString(`{}`)
	_ = doc.Set("prompt_tokens", c.usage.promptTokens)
	_ = doc.Set("completion_tokens", c.usage.completionToken)
	total := c.usage.totalTokens
	if total == 0 {
		total = c.usage.promptTokens + c.usage.completionToken
	}
	_ = doc.Set("total_tokens", total)
	if c.usage.cacheRead > 0 {
		_ = doc.Set("prompt_tokens_details.cached_tokens", c.usage.cacheRead)
	}
	if c.usage.cacheWrite > 0 {
		_ = doc.Set("cache_creation_input_tokens", c.usage.cacheWrite)
	}
	if c.usage.reasoningTokens > 0 {
		_ = doc.Set("completion_tokens_details.reasoning_tokens", c.usage.reasoningTokens)
	}
	return doc
}

func parseTraexErrorEvent(data []byte) *TraexUpstreamError {
	root := ojson.ParseBytes(data)
	if !root.IsObject() {
		raw := strings.TrimSpace(string(data))
		return &TraexUpstreamError{
			Status:  TraexErrorStatus(0, raw, ""),
			Message: raw,
		}
	}
	code := root.Get("code").Int()
	msg := strings.TrimSpace(root.Get("message").String())
	detail := strings.TrimSpace(root.Get("error").String())
	if detail == "" {
		detail = strings.TrimSpace(root.Get("error_detail").String())
	}
	if msg == "" {
		msg = detail
	}
	if msg == "" {
		msg = strings.TrimSpace(string(data))
	}
	return &TraexUpstreamError{
		Status:  TraexErrorStatus(code, msg, detail),
		Code:    code,
		Message: msg,
		Detail:  detail,
	}
}
