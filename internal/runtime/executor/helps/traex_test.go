package helps

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
)

func TestTraexSSEReader(t *testing.T) {
	stream := strings.Join([]string{
		": keepalive comment",
		"event: metadata",
		`data: {"model":"seed-code-ultrafast"}`,
		"",
		"event: progress_notice",
		"data: ;Processing",
		"",
		"event: output",
		`data: {"response":"hello"}`,
		"",
		"event: done",
		`data: {"finish_reason":"stop"}`,
	}, "\r\n")

	reader := NewTraexSSEReader(strings.NewReader(stream))
	var events []TraexSSEEvent
	for {
		ev, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		events = append(events, ev)
	}
	if len(events) != 4 {
		t.Fatalf("got %d events, want 4: %+v", len(events), events)
	}
	if events[0].Event != "metadata" || events[1].Event != "progress_notice" || string(events[1].Data) != ";Processing" || events[2].Event != "output" || events[3].Event != "done" {
		t.Fatalf("unexpected events: %+v", events)
	}
}

func TestTraexSSEReaderUnframedJSONError(t *testing.T) {
	reader := NewTraexSSEReader(strings.NewReader(`{"code":1001,"message":"ErrNoAuth"}`))
	ev, err := reader.Next()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ev.Event != "error" || !strings.Contains(string(ev.Data), "ErrNoAuth") {
		t.Fatalf("unexpected event: %+v", ev)
	}
}

func TestBuildTraexRequestDoc(t *testing.T) {
	spec, ok := registry.LookupTraexModel("seed-code-ultrafast")
	if !ok {
		t.Fatal("seed-code-ultrafast not found in static catalog")
	}
	payload := []byte(`{
		"model": "seed-code-ultrafast",
		"messages": [
			{"role": "developer", "content": "Be terse."},
			{"role": "user", "content": [
				{"type": "text", "text": "Check weather"},
				{"type": "image_url", "image_url": {"url": "data:image/png;base64,AAAA", "detail": "low"}}
			]},
			{"role": "assistant", "content": null, "tool_calls": [
				{"id": "call_1", "type": "function", "function": {"name": "get_weather", "arguments": "{\"city\":\"Tokyo\"}"}}
			]},
			{"role": "tool", "tool_call_id": "call_1", "content": "Sunny 25C"}
		],
		"tools": [
			{"type": "function", "function": {
				"name": "get_weather",
				"description": "Fetch weather",
				"parameters": {"type": "object", "properties": {"city": {"type": "string"}}, "required": ["city"]}
			}}
		],
		"tool_choice": {"type": "function", "function": {"name": "get_weather"}},
		"parallel_tool_calls": true,
		"max_completion_tokens": 512,
		"reasoning_effort": "high",
		"response_format": {"type": "json_object"}
	}`)

	doc, err := BuildTraexRequestDoc(payload, spec, "", "sess-123")
	if err != nil {
		t.Fatalf("BuildTraexRequestDoc failed: %v", err)
	}
	out := doc.Bytes()
	root := ojson.ParseBytes(out)

	if root.Get("function").String() != "traecli_next" {
		t.Fatalf("function = %q", root.Get("function").String())
	}
	if root.Get("config_name").String() != "Doubao-Seed-Code-UltraFast" || root.Get("model_name").String() != "Doubao-Seed-Code-UltraFast__dev" {
		t.Fatalf("model mapping mismatch: config=%q model=%q", root.Get("config_name").String(), root.Get("model_name").String())
	}
	if root.Get("messages.0.role").String() != "system" || root.Get("messages.0.content.0.text").String() != "Be terse." {
		t.Fatalf("developer role not normalized: %s", root.Get("messages.0").Raw)
	}
	if root.Get("messages.1.content.1.type").String() != "image_url" || root.Get("messages.1.content.1.image_url.detail").String() != "low" {
		t.Fatalf("image_url not preserved: %s", root.Get("messages.1").Raw)
	}
	// Assistant tool_calls must use function_call, not function.
	if root.Get("messages.2.tool_calls.0.function_call.name").String() != "get_weather" {
		t.Fatalf("assistant tool_calls did not map to function_call: %s", root.Get("messages.2").Raw)
	}
	if root.Get("messages.2.tool_calls.0.function").Exists() {
		t.Fatalf("assistant tool_calls should not contain OpenAI function key: %s", root.Get("messages.2").Raw)
	}
	if root.Get("messages.3.role").String() != "tool" || root.Get("messages.3.tool_call_id").String() != "call_1" || root.Get("messages.3.content.0.text").String() != "Sunny 25C" {
		t.Fatalf("tool message mismatch: %s", root.Get("messages.3").Raw)
	}
	// Tool parameters MUST be a JSON string.
	params := root.Get("tools.0.function.parameters")
	if params.Type != ojson.String {
		t.Fatalf("tools.0.function.parameters type = %v, want String (raw=%s)", params.Type, params.Raw)
	}
	if !ojson.Valid(params.String()) || ojson.Get(params.String(), "required.0").String() != "city" {
		t.Fatalf("tools.0.function.parameters string invalid: %q", params.String())
	}
	if root.Get("tool_choice").String() != "required" {
		t.Fatalf("tool_choice = %q, want required", root.Get("tool_choice").String())
	}
	if root.Get("max_tokens").Int() != 512 || root.Get("reasoning_effort").String() != "high" || !root.Get("parallel_tool_calls").Bool() {
		t.Fatalf("scalar options mismatch: %s", out)
	}
	if root.Get("response_format.type").String() != "json_object" {
		t.Fatalf("response_format mismatch: %s", out)
	}
	if root.Get("user_input").String() != "Check weather" {
		t.Fatalf("user_input = %q, want 'Check weather'", root.Get("user_input").String())
	}
}

func TestBuildTraexRequestDocEmptyMessagesError(t *testing.T) {
	spec, _ := registry.LookupTraexModel("seed-code-ultrafast")
	if _, err := BuildTraexRequestDoc([]byte(`{"messages":[]}`), spec, "", "s1"); err == nil {
		t.Fatal("expected error for empty messages")
	}
}

func TestTraexOpenAIConverterStreamingAndNonStreaming(t *testing.T) {
	conv := NewTraexOpenAIConverter("seed-code-ultrafast")
	inputEvents := []TraexSSEEvent{
		{Event: "progress_notice", Data: []byte(";Processing")},
		{Event: "queue_begin", Data: []byte(`{"queue_id":"q1"}`)},
		{Event: "request_wait_in_queue", Data: []byte(`{"position":5}`)},
		{Event: "queue_end", Data: []byte(`{"queue_id":"q1"}`)},
		{Event: "metadata", Data: []byte(`{"model":"seed-code-ultrafast"}`)},
		{Event: "timing_cost", Data: []byte(`{"name":"llm_raw_chat_v2"}`)},
		{Event: "output", Data: []byte(`{"response":"","reasoning_content":"Think ","tool_calls":null}`)},
		{Event: "thought", Data: []byte(`{"thought":"more."}`)},
		{Event: "thought", Data: []byte(`{"thought":"sensitive content"}`)},
		{Event: "output", Data: []byte(`{"response":"Hello ","reasoning_content":null,"tool_calls":null}`)},
		{Event: "output", Data: []byte(`{"response":"world","reasoning_content":null,"tool_calls":null}`)},
		{Event: "token_usage", Data: []byte(`{"prompt_tokens":100,"completion_tokens":25,"total_tokens":125,"cache_read_input_tokens":40,"cache_creation_input_tokens":10,"reasoning_tokens":12}`)},
		{Event: "done", Data: []byte(`{"finish_reason":"stop"}`)},
	}

	var chunks [][]byte
	for _, ev := range inputEvents {
		emitted, err := conv.Handle(ev)
		if err != nil {
			t.Fatalf("Handle(%s) error: %v", ev.Event, err)
		}
		chunks = append(chunks, emitted...)
	}
	tail, err := conv.Finish()
	if err != nil {
		t.Fatalf("Finish error: %v", err)
	}
	chunks = append(chunks, tail...)

	if len(chunks) != 6 {
		t.Fatalf("got %d chunks, want 6 (2 reasoning + 2 content + 1 finish/usage + [DONE]): %q", len(chunks), chunks)
	}
	if string(chunks[len(chunks)-1]) != "[DONE]" {
		t.Fatalf("last chunk = %q, want [DONE]", chunks[len(chunks)-1])
	}
	finishChunk := ojson.ParseBytes(chunks[len(chunks)-2])
	if finishChunk.Get("choices.0.finish_reason").String() != "stop" {
		t.Fatalf("finish_reason = %q", finishChunk.Get("choices.0.finish_reason").String())
	}
	if finishChunk.Get("usage.prompt_tokens").Int() != 100 || finishChunk.Get("usage.prompt_tokens_details.cached_tokens").Int() != 40 || finishChunk.Get("usage.completion_tokens_details.reasoning_tokens").Int() != 12 {
		t.Fatalf("usage chunk mismatch: %s", chunks[len(chunks)-2])
	}

	msg := ojson.ParseBytes(conv.Message())
	if msg.Get("choices.0.message.content").String() != "Hello world" {
		t.Fatalf("aggregated content = %q", msg.Get("choices.0.message.content").String())
	}
	if msg.Get("choices.0.message.reasoning_content").String() != "Think more." {
		t.Fatalf("aggregated reasoning = %q", msg.Get("choices.0.message.reasoning_content").String())
	}
	if msg.Get("usage.total_tokens").Int() != 125 {
		t.Fatalf("aggregated usage mismatch: %s", msg.Raw)
	}
}

func TestTraexOpenAIConverterToolCalls(t *testing.T) {
	conv := NewTraexOpenAIConverter("seed-code-ultrafast")
	events := []TraexSSEEvent{
		{Event: "output", Data: []byte(`{"response":"","reasoning_content":null,"tool_calls":[{"index":0,"id":"call_abc","type":"function","function_call":{"name":"get_weather","arguments":""}}]}`)},
		{Event: "output", Data: []byte(`{"response":"","reasoning_content":null,"tool_calls":[{"index":0,"id":"","type":"","function_call":{"name":"","arguments":"{\"city\":"}}]}`)},
		{Event: "output", Data: []byte(`{"response":"","reasoning_content":null,"tool_calls":[{"index":0,"id":"","type":"","function_call":{"name":"","arguments":"\"Tokyo\"}"}}]}`)},
		{Event: "done", Data: []byte(`{"finish_reason":"tool_calls"}`)},
	}

	var chunks [][]byte
	for _, ev := range events {
		emitted, err := conv.Handle(ev)
		if err != nil {
			t.Fatalf("Handle error: %v", err)
		}
		chunks = append(chunks, emitted...)
	}

	// First tool delta has id, type, function.name.
	first := ojson.ParseBytes(chunks[0])
	if first.Get("choices.0.delta.tool_calls.0.id").String() != "call_abc" ||
		first.Get("choices.0.delta.tool_calls.0.function.name").String() != "get_weather" {
		t.Fatalf("first tool delta mismatch: %s", chunks[0])
	}
	// Continuation delta must not emit empty id/name.
	second := ojson.ParseBytes(chunks[1])
	if second.Get("choices.0.delta.tool_calls.0.id").Exists() || second.Get("choices.0.delta.tool_calls.0.function.name").Exists() {
		t.Fatalf("continuation tool delta should omit empty id/name: %s", chunks[1])
	}
	if second.Get("choices.0.delta.tool_calls.0.function.arguments").String() != `{"city":` {
		t.Fatalf("continuation arguments mismatch: %s", chunks[1])
	}

	msg := ojson.ParseBytes(conv.Message())
	if msg.Get("choices.0.finish_reason").String() != "tool_calls" {
		t.Fatalf("finish_reason = %q", msg.Get("choices.0.finish_reason").String())
	}
	if msg.Get("choices.0.message.tool_calls.0.function.name").String() != "get_weather" ||
		msg.Get("choices.0.message.tool_calls.0.function.arguments").String() != `{"city":"Tokyo"}` {
		t.Fatalf("aggregated tool call mismatch: %s", msg.Raw)
	}
}

func TestTraexOpenAIConverterToolCallsDeduplicatesRepeatedMetadata(t *testing.T) {
	conv := NewTraexOpenAIConverter("seed-code-ultrafast")
	events := []TraexSSEEvent{
		{Event: "output", Data: []byte(`{"response":"","reasoning_content":null,"tool_calls":[{"index":0,"id":"call_1","type":"function","function_call":{"name":"get_weather","arguments":""}}]}`)},
		{Event: "output", Data: []byte(`{"response":"","reasoning_content":null,"tool_calls":[{"index":0,"id":"call_1","type":"function","function_call":{"name":"get_weather","arguments":"{\"city\":"}}]}`)},
		// Duplicate metadata-only frame with empty arguments should be dropped completely.
		{Event: "output", Data: []byte(`{"response":"","reasoning_content":null,"tool_calls":[{"index":0,"id":"call_1","type":"function","function_call":{"name":"get_weather","arguments":""}}]}`)},
		{Event: "output", Data: []byte(`{"response":"","reasoning_content":null,"tool_calls":[{"index":0,"id":"call_1","type":"function","function_call":{"name":"get_weather","arguments":"\"Tokyo\"}"}}]}`)},
		// Second tool call at index 1 must still emit its own initial metadata once.
		{Event: "output", Data: []byte(`{"response":"","reasoning_content":null,"tool_calls":[{"index":1,"id":"call_2","type":"function","function_call":{"name":"get_time","arguments":"{\"tz\":"}}]}`)},
		{Event: "output", Data: []byte(`{"response":"","reasoning_content":null,"tool_calls":[{"index":1,"id":"call_2","type":"function","function_call":{"name":"get_time","arguments":"\"JST\"}"}}]}`)},
		{Event: "done", Data: []byte(`{"finish_reason":"tool_calls"}`)},
	}

	var chunks [][]byte
	for _, ev := range events {
		emitted, err := conv.Handle(ev)
		if err != nil {
			t.Fatalf("Handle error: %v", err)
		}
		chunks = append(chunks, emitted...)
	}

	// Expected chunks: 3 for call_1 + 2 for call_2 + 1 finish + [DONE] = 7.
	if len(chunks) != 7 {
		t.Fatalf("got %d chunks, want 7: %q", len(chunks), chunks)
	}

	// Chunk 0: initial metadata for call_1.
	c0 := ojson.ParseBytes(chunks[0]).Get("choices.0.delta.tool_calls.0")
	if c0.Get("id").String() != "call_1" || c0.Get("type").String() != "function" || c0.Get("function.name").String() != "get_weather" {
		t.Fatalf("chunk 0 mismatch: %s", chunks[0])
	}

	// Chunks 1 & 2: continuation args for call_1 must omit repeated id, type, and function.name.
	for _, idx := range []int{1, 2} {
		tc := ojson.ParseBytes(chunks[idx]).Get("choices.0.delta.tool_calls.0")
		if tc.Get("id").Exists() || tc.Get("type").Exists() || tc.Get("function.name").Exists() {
			t.Fatalf("continuation chunk %d re-emitted metadata: %s", idx, chunks[idx])
		}
	}
	if ojson.ParseBytes(chunks[1]).Get("choices.0.delta.tool_calls.0.function.arguments").String() != `{"city":` {
		t.Fatalf("chunk 1 arguments mismatch: %s", chunks[1])
	}
	if ojson.ParseBytes(chunks[2]).Get("choices.0.delta.tool_calls.0.function.arguments").String() != `"Tokyo"}` {
		t.Fatalf("chunk 2 arguments mismatch: %s", chunks[2])
	}

	// Chunk 3: initial metadata + first args for call_2.
	c3 := ojson.ParseBytes(chunks[3]).Get("choices.0.delta.tool_calls.0")
	if c3.Get("index").Int() != 1 || c3.Get("id").String() != "call_2" || c3.Get("type").String() != "function" || c3.Get("function.name").String() != "get_time" {
		t.Fatalf("chunk 3 mismatch: %s", chunks[3])
	}

	// Chunk 4: continuation for call_2 must omit repeated id, type, and function.name.
	c4 := ojson.ParseBytes(chunks[4]).Get("choices.0.delta.tool_calls.0")
	if c4.Get("index").Int() != 1 || c4.Get("id").Exists() || c4.Get("type").Exists() || c4.Get("function.name").Exists() {
		t.Fatalf("chunk 4 re-emitted metadata: %s", chunks[4])
	}

	// Final aggregated message.
	msg := ojson.ParseBytes(conv.Message())
	if msg.Get("choices.0.message.tool_calls.0.id").String() != "call_1" ||
		msg.Get("choices.0.message.tool_calls.0.function.name").String() != "get_weather" ||
		msg.Get("choices.0.message.tool_calls.0.function.arguments").String() != `{"city":"Tokyo"}` {
		t.Fatalf("aggregated call 0 mismatch: %s", msg.Raw)
	}
	if msg.Get("choices.0.message.tool_calls.1.id").String() != "call_2" ||
		msg.Get("choices.0.message.tool_calls.1.function.name").String() != "get_time" ||
		msg.Get("choices.0.message.tool_calls.1.function.arguments").String() != `{"tz":"JST"}` {
		t.Fatalf("aggregated call 1 mismatch: %s", msg.Raw)
	}
}

func TestTraexOpenAIConverterErrorsAndEmptyStream(t *testing.T) {
	cases := []struct {
		name       string
		ev         TraexSSEEvent
		wantStatus int
	}{
		{"auth_1001", TraexSSEEvent{Event: "error", Data: []byte(`{"code":1001,"message":"ErrNoAuth"}`)}, http.StatusUnauthorized},
		{"queue_4050", TraexSSEEvent{Event: "error", Data: []byte(`{"code":4050,"message":"The current model's request queue is full."}`)}, http.StatusTooManyRequests},
		{"param_4001", TraexSSEEvent{Event: "error", Data: []byte(`{"code":4001,"message":"param is invalid"}`)}, http.StatusBadRequest},
		{"tool_4027", TraexSSEEvent{Event: "error", Data: []byte(`{"code":4027,"message":"invalid_function_parameters"}`)}, http.StatusBadRequest},
		{"security", TraexSSEEvent{Event: "content_security", Data: []byte(`blocked`)}, http.StatusBadRequest},
		{"unknown", TraexSSEEvent{Event: "error", Data: []byte(`{"code":9999,"message":"internal failure"}`)}, http.StatusBadGateway},
	}
	for _, tc := range cases {
		conv := NewTraexOpenAIConverter("seed-code-ultrafast")
		_, err := conv.Handle(tc.ev)
		var up *TraexUpstreamError
		if !errors.As(err, &up) || up.Status != tc.wantStatus {
			t.Fatalf("%s: got err=%v, want status %d", tc.name, err, tc.wantStatus)
		}
	}

	emptyConv := NewTraexOpenAIConverter("seed-code-ultrafast")
	if _, errEmpty := emptyConv.Finish(); errEmpty == nil {
		t.Fatal("expected error for empty stream without done event")
	}
}
