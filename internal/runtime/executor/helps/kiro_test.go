package helps

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
)

// encodeKiroTestFrame builds an AWS event-stream frame with string headers.
func encodeKiroTestFrame(headers [][2]string, payload string) []byte {
	var hb bytes.Buffer
	for _, h := range headers {
		hb.WriteByte(byte(len(h[0])))
		hb.WriteString(h[0])
		hb.WriteByte(7)
		_ = binary.Write(&hb, binary.BigEndian, uint16(len(h[1])))
		hb.WriteString(h[1])
	}
	total := 12 + hb.Len() + len(payload) + 4
	buf := make([]byte, 0, total)
	buf = binary.BigEndian.AppendUint32(buf, uint32(total))
	buf = binary.BigEndian.AppendUint32(buf, uint32(hb.Len()))
	buf = binary.BigEndian.AppendUint32(buf, crc32.ChecksumIEEE(buf[:8]))
	buf = append(buf, hb.Bytes()...)
	buf = append(buf, payload...)
	return binary.BigEndian.AppendUint32(buf, crc32.ChecksumIEEE(buf))
}

func kiroTestEvent(eventType, payload string) []byte {
	return encodeKiroTestFrame([][2]string{{":event-type", eventType}, {":content-type", "application/json"}, {":message-type", "event"}}, payload)
}

func TestKiroEventReaderDecodesFrames(t *testing.T) {
	stream := append(kiroTestEvent("assistantResponseEvent", `{"content":"Hi"}`), kiroTestEvent("meteringEvent", `{"usage":0.1}`)...)
	r := NewKiroEventReader(bytes.NewReader(stream))
	ev, err := r.Next()
	if err != nil || ev.EventType != "assistantResponseEvent" || ev.MessageType != "event" || string(ev.Payload) != `{"content":"Hi"}` {
		t.Fatalf("first event = %+v, err=%v", ev, err)
	}
	if ev, err = r.Next(); err != nil || ev.EventType != "meteringEvent" {
		t.Fatalf("second event = %+v, err=%v", ev, err)
	}
	if _, err = r.Next(); !errors.Is(err, io.EOF) {
		t.Fatalf("expected EOF, got %v", err)
	}
}

func TestKiroEventReaderRejectsCorruptFrames(t *testing.T) {
	frame := kiroTestEvent("assistantResponseEvent", `{"content":"Hi"}`)
	corrupt := bytes.Clone(frame)
	corrupt[len(corrupt)-6] ^= 0xff
	if _, err := NewKiroEventReader(bytes.NewReader(corrupt)).Next(); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("expected checksum error, got %v", err)
	}
	if _, err := NewKiroEventReader(bytes.NewReader(frame[:len(frame)-3])).Next(); err == nil || errors.Is(err, io.EOF) {
		t.Fatalf("expected truncation error, got %v", err)
	}
}

func TestKiroEventReaderExceptionType(t *testing.T) {
	frame := encodeKiroTestFrame([][2]string{{":exception-type", "ThrottlingException"}, {":message-type", "exception"}}, `{"message":"slow down"}`)
	ev, err := NewKiroEventReader(bytes.NewReader(frame)).Next()
	if err != nil {
		t.Fatal(err)
	}
	_, errHandle := NewKiroClaudeConverter("m", 1000).Handle(ev)
	var upstream *KiroUpstreamError
	if !errors.As(errHandle, &upstream) || upstream.Status != 429 || upstream.Message != "slow down" {
		t.Fatalf("expected throttling error, got %v", errHandle)
	}
}

func kiroSpec(t *testing.T, id string) registry.KiroModelSpec {
	t.Helper()
	spec, ok := registry.LookupKiroModel(id)
	if !ok {
		t.Fatalf("model %s missing", id)
	}
	return spec
}

func TestBuildKiroRequestConversation(t *testing.T) {
	claude := `{
	  "model":"claude-sonnet-4.5",
	  "system":[{"type":"text","text":"Be brief."}],
	  "tools":[{"name":"get_weather","description":"","input_schema":{"type":"object","properties":{"city":{"type":"string"}}}},{"type":"web_search_20250305","name":"web_search"}],
	  "messages":[
	    {"role":"user","content":"Weather?"},
	    {"role":"user","content":[{"type":"text","text":"In Paris."},{"type":"image","source":{"type":"base64","media_type":"image/jpeg","data":"AAAA"}}]},
	    {"role":"assistant","content":[{"type":"thinking","thinking":"hmm","signature":"s"},{"type":"tool_use","id":"tu_1","name":"get_weather","input":{"city":"Paris"}}]},
	    {"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_1","content":[{"type":"text","text":"Sunny"}]}]}
	  ]}`
	out, err := BuildKiroRequest([]byte(claude), kiroSpec(t, "claude-sonnet-4.5"), "conv-1")
	if err != nil {
		t.Fatal(err)
	}
	root := ojson.ParseBytes(out)
	if got := root.Get("conversationState.conversationId").String(); got != "conv-1" {
		t.Fatalf("conversationId = %q", got)
	}
	history := root.Get("conversationState.history").Array()
	if len(history) != 2 {
		t.Fatalf("history len = %d: %s", len(history), out)
	}
	first := history[0].Get("userInputMessage")
	if got := first.Get("content").String(); got != "Be brief.\n\nWeather?\n\nIn Paris." {
		t.Fatalf("first content = %q", got)
	}
	if got := first.Get("images.0.format").String(); got != "jpeg" {
		t.Fatalf("image format = %q", got)
	}
	assistant := history[1].Get("assistantResponseMessage")
	if assistant.Get("content").String() != "." || assistant.Get("toolUses.0.toolUseId").String() != "tu_1" || assistant.Get("toolUses.0.input.city").String() != "Paris" {
		t.Fatalf("assistant = %s", assistant.Raw)
	}
	current := root.Get("conversationState.currentMessage.userInputMessage")
	if current.Get("modelId").String() != "claude-sonnet-4.5" || current.Get("origin").String() != "AI_EDITOR" {
		t.Fatalf("current = %s", current.Raw)
	}
	if got := current.Get("userInputMessageContext.toolResults.0.content.0.text").String(); got != "Sunny" {
		t.Fatalf("tool result = %q", got)
	}
	tools := current.Get("userInputMessageContext.tools").Array()
	if len(tools) != 1 || tools[0].Get("toolSpecification.description").String() != "get_weather" {
		t.Fatalf("tools = %s", current.Get("userInputMessageContext.tools").Raw)
	}
	if current.Get("additionalModelRequestFields").Exists() {
		t.Fatalf("unexpected reasoning fields for model without reasoning: %s", current.Raw)
	}
}

func TestBuildKiroRequestTrailingAssistantAndUpstreamID(t *testing.T) {
	claude := `{"messages":[{"role":"assistant","content":"prefill"}]}`
	out, err := BuildKiroRequest([]byte(claude), kiroSpec(t, "kiro-auto"), "c")
	if err != nil {
		t.Fatal(err)
	}
	root := ojson.ParseBytes(out)
	history := root.Get("conversationState.history").Array()
	if len(history) != 2 || history[0].Get("userInputMessage.content").String() != kiroEmptyUserContent {
		t.Fatalf("history = %s", root.Get("conversationState.history").Raw)
	}
	current := root.Get("conversationState.currentMessage.userInputMessage")
	if current.Get("content").String() != kiroEmptyUserContent || current.Get("modelId").String() != "auto" {
		t.Fatalf("current = %s", current.Raw)
	}
	if _, err = BuildKiroRequest([]byte(`{"messages":[]}`), kiroSpec(t, "kiro-auto"), "c"); err == nil {
		t.Fatal("expected error for empty messages")
	}
}

func TestBuildKiroRequestReasoningFields(t *testing.T) {
	tests := []struct {
		name, model, body, want string
	}{
		{"claude adaptive effort", "claude-opus-4.8", `{"thinking":{"type":"adaptive"},"output_config":{"effort":"xhigh"}}`, `{"thinking":{"type":"adaptive","display":"summarized"},"output_config":{"effort":"xhigh"}}`},
		{"claude budget maps to effort", "claude-sonnet-4.6", `{"thinking":{"type":"enabled","budget_tokens":20000}}`, `{"thinking":{"type":"adaptive","display":"summarized"},"output_config":{"effort":"high"}}`},
		{"claude unsupported effort dropped", "claude-sonnet-4.6", `{"thinking":{"type":"adaptive"},"output_config":{"effort":"xhigh"}}`, `{"thinking":{"type":"adaptive","display":"summarized"}}`},
		{"claude disable", "claude-sonnet-5.5", `{"thinking":{"type":"disabled"}}`, `{"thinking":{"type":"between_tools"}}`},
		{"claude cannot disable", "claude-opus-5.5", `{"thinking":{"type":"disabled"}}`, ``},
		{"gpt effort", "gpt-5.6-luna", `{"thinking":{"type":"adaptive"},"output_config":{"effort":"low"}}`, `{"reasoning":{"effort":"low"}}`},
		{"gpt disable", "gpt-5.6-luna", `{"thinking":{"type":"disabled"}}`, `{"reasoning":{"effort":"none"}}`},
		{"no thinking", "claude-opus-4.8", `{}`, ``},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			doc := ojson.NewDocString(tt.body)
			_ = doc.SetRaw("messages", `[{"role":"user","content":"hi"}]`)
			out, err := BuildKiroRequest(doc.Bytes(), kiroSpec(t, tt.model), "c")
			if err != nil {
				t.Fatal(err)
			}
			got := ojson.GetBytes(out, "conversationState.currentMessage.userInputMessage.additionalModelRequestFields").Raw
			if got != tt.want {
				t.Fatalf("additionalModelRequestFields = %s, want %s", got, tt.want)
			}
		})
	}
}

func runKiroConverter(t *testing.T, events ...[]byte) (*KiroClaudeConverter, string) {
	t.Helper()
	conv := NewKiroClaudeConverter("claude-sonnet-4.5", 200000)
	r := NewKiroEventReader(bytes.NewReader(bytes.Join(events, nil)))
	var sse bytes.Buffer
	for {
		ev, err := r.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		out, err := conv.Handle(ev)
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range out {
			sse.Write(o)
		}
	}
	for _, o := range conv.Finish() {
		sse.Write(o)
	}
	return conv, sse.String()
}

func TestKiroConverterThinkingTextAndTools(t *testing.T) {
	conv, sse := runKiroConverter(t,
		kiroTestEvent("reasoningContentEvent", `{"text":"Let me think"}`),
		kiroTestEvent("reasoningContentEvent", `{"signature":"sig"}`),
		kiroTestEvent("assistantResponseEvent", `{"content":"Checking."}`),
		kiroTestEvent("toolUseEvent", `{"name":"get_weather","toolUseId":"t1"}`),
		kiroTestEvent("toolUseEvent", `{"input":"{\"city\": \"Pa","name":"get_weather","toolUseId":"t1"}`),
		kiroTestEvent("toolUseEvent", `{"input":"ris\"}","name":"get_weather","toolUseId":"t1"}`),
		kiroTestEvent("toolUseEvent", `{"name":"get_weather","stop":true,"toolUseId":"t1"}`),
		kiroTestEvent("toolUseEvent", `{"name":"noop","toolUseId":"t2"}`),
		kiroTestEvent("toolUseEvent", `{"name":"noop","stop":true,"toolUseId":"t2"}`),
		kiroTestEvent("contextUsageEvent", `{"contextUsagePercentage":1.5}`),
		kiroTestEvent("meteringEvent", `{"usage":0.01}`),
	)
	for _, want := range []string{
		"event: message_start\n",
		`"content_block":{"type":"thinking","thinking":"","signature":""}`,
		`"delta":{"type":"thinking_delta","thinking":"Let me think"}`,
		`"delta":{"type":"signature_delta","signature":"sig"}`,
		`"delta":{"type":"text_delta","text":"Checking."}`,
		`"content_block":{"type":"tool_use","input":{},"id":"t1","name":"get_weather"}`,
		`"partial_json":"{\"city\": \"Pa"`,
		`"partial_json":"{}"`,
		`"stop_reason":"tool_use"`,
		`"input_tokens":3000`,
		"event: message_stop\n",
	} {
		if !strings.Contains(sse, want) {
			t.Fatalf("SSE missing %s\n%s", want, sse)
		}
	}
	if strings.Count(sse, "event: content_block_start") != 4 || strings.Count(sse, "event: content_block_stop") != 4 {
		t.Fatalf("unbalanced blocks:\n%s", sse)
	}
	msg := ojson.ParseBytes(conv.Message())
	if msg.Get("content.0.thinking").String() != "Let me think" || msg.Get("content.0.signature").String() != "sig" ||
		msg.Get("content.1.text").String() != "Checking." || msg.Get("content.2.input.city").String() != "Paris" ||
		msg.Get("content.3.input").Raw != "{}" || msg.Get("stop_reason").String() != "tool_use" || msg.Get("usage.input_tokens").Int() != 3000 {
		t.Fatalf("message = %s", msg.Raw)
	}
}

func TestKiroConverterEmptyStream(t *testing.T) {
	conv, sse := runKiroConverter(t)
	if !strings.Contains(sse, "message_start") || !strings.Contains(sse, `"stop_reason":"end_turn"`) || !strings.Contains(sse, "message_stop") {
		t.Fatalf("sse = %s", sse)
	}
	if conv.HasContent() {
		t.Fatal("unexpected content")
	}
}
