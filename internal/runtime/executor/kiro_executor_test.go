package executor

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func kiroFrame(eventType, payload string) []byte {
	var hb bytes.Buffer
	for _, h := range [][2]string{{":event-type", eventType}, {":content-type", "application/json"}, {":message-type", "event"}} {
		hb.WriteByte(byte(len(h[0])))
		hb.WriteString(h[0])
		hb.WriteByte(7)
		_ = binary.Write(&hb, binary.BigEndian, uint16(len(h[1])))
		hb.WriteString(h[1])
	}
	total := 12 + hb.Len() + len(payload) + 4
	buf := binary.BigEndian.AppendUint32(nil, uint32(total))
	buf = binary.BigEndian.AppendUint32(buf, uint32(hb.Len()))
	buf = binary.BigEndian.AppendUint32(buf, crc32.ChecksumIEEE(buf[:8]))
	buf = append(buf, hb.Bytes()...)
	buf = append(buf, payload...)
	return binary.BigEndian.AppendUint32(buf, crc32.ChecksumIEEE(buf))
}

type kiroTestUpstream struct {
	mu     sync.Mutex
	bodies [][]byte
	auth   []string
}

func newKiroTestServer(t *testing.T, status int, frames ...[]byte) (*httptest.Server, *kiroTestUpstream) {
	t.Helper()
	rec := &kiroTestUpstream{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		rec.mu.Lock()
		rec.bodies = append(rec.bodies, body)
		rec.auth = append(rec.auth, r.Header.Get("Authorization"))
		rec.mu.Unlock()
		if r.URL.Path != "/generateAssistantResponse" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if status != http.StatusOK {
			w.Header().Set("x-amzn-ErrorType", "AccessDeniedException:http://internal.amazon.com/")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"message":"The bearer token included in the request is invalid.","reason":null}`))
			return
		}
		w.Header().Set("Content-Type", "application/vnd.amazon.eventstream")
		for _, f := range frames {
			_, _ = w.Write(f)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, rec
}

func kiroTestAuth(baseURL string) *cliproxyauth.Auth {
	return &cliproxyauth.Auth{
		ID:         "kiro-test.json",
		Provider:   "kiro",
		Attributes: map[string]string{"base_url": baseURL},
		Metadata:   map[string]any{"type": "kiro", "access_token": "tok-123", "refresh_token": "r", "client_id": "c", "client_secret": "s"},
	}
}

func TestKiroExecutorOpenAINonStream(t *testing.T) {
	srv, rec := newKiroTestServer(t, http.StatusOK,
		kiroFrame("assistantResponseEvent", `{"content":"Hello"}`),
		kiroFrame("assistantResponseEvent", `{"content":" world"}`),
		kiroFrame("contextUsageEvent", `{"contextUsagePercentage":1}`),
	)
	exec := NewKiroExecutor(&config.Config{})
	resp, err := exec.Execute(t.Context(), kiroTestAuth(srv.URL), cliproxyexecutor.Request{
		Model:   "claude-sonnet-4.5",
		Payload: []byte(`{"model":"claude-sonnet-4.5","messages":[{"role":"system","content":"Be nice."},{"role":"user","content":"Hi"}]}`),
	}, cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatOpenAI})
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	out := ojson.ParseBytes(resp.Payload)
	if got := out.Get("choices.0.message.content").String(); got != "Hello world" {
		t.Fatalf("content = %q; payload=%s", got, resp.Payload)
	}
	if got := out.Get("choices.0.finish_reason").String(); got != "stop" {
		t.Fatalf("finish_reason = %q", got)
	}
	if out.Get("usage.prompt_tokens").Int() != 2000 {
		t.Fatalf("usage = %s", out.Get("usage").Raw)
	}
	if len(rec.bodies) != 1 || rec.auth[0] != "Bearer tok-123" {
		t.Fatalf("upstream calls = %d auth=%v", len(rec.bodies), rec.auth)
	}
	sent := ojson.ParseBytes(rec.bodies[0])
	current := sent.Get("conversationState.currentMessage.userInputMessage")
	if current.Get("modelId").String() != "claude-sonnet-4.5" || !strings.Contains(current.Get("content").String(), "Be nice.") || !strings.HasSuffix(current.Get("content").String(), "Hi") {
		t.Fatalf("upstream body = %s", rec.bodies[0])
	}
}

func TestKiroExecutorOpenAIStreamToolCall(t *testing.T) {
	srv, _ := newKiroTestServer(t, http.StatusOK,
		kiroFrame("toolUseEvent", `{"name":"get_weather","toolUseId":"tooluse_1"}`),
		kiroFrame("toolUseEvent", `{"input":"{\"city\":\"Paris\"}","name":"get_weather","toolUseId":"tooluse_1"}`),
		kiroFrame("toolUseEvent", `{"name":"get_weather","stop":true,"toolUseId":"tooluse_1"}`),
	)
	exec := NewKiroExecutor(&config.Config{})
	result, err := exec.ExecuteStream(t.Context(), kiroTestAuth(srv.URL), cliproxyexecutor.Request{
		Model: "claude-sonnet-4.5",
		Payload: []byte(`{"model":"claude-sonnet-4.5","stream":true,"messages":[{"role":"user","content":"Weather in Paris?"}],
		  "tools":[{"type":"function","function":{"name":"get_weather","description":"weather","parameters":{"type":"object","properties":{"city":{"type":"string"}}}}}]}`),
	}, cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatOpenAI, Stream: true})
	if err != nil {
		t.Fatalf("ExecuteStream() error = %v", err)
	}
	var all strings.Builder
	for chunk := range result.Chunks {
		if chunk.Err != nil {
			t.Fatalf("stream error: %v", chunk.Err)
		}
		all.Write(chunk.Payload)
		all.WriteByte('\n')
	}
	got := all.String()
	for _, want := range []string{`"name":"get_weather"`, `"id":"tooluse_1"`, `\"city\":\"Paris\"`, `"finish_reason":"tool_calls"`} {
		if !strings.Contains(got, want) {
			t.Fatalf("stream missing %s:\n%s", want, got)
		}
	}
}

func TestKiroExecutorClaudeStreamPassthrough(t *testing.T) {
	srv, rec := newKiroTestServer(t, http.StatusOK,
		kiroFrame("reasoningContentEvent", `{"text":"thinking..."}`),
		kiroFrame("assistantResponseEvent", `{"content":"Done"}`),
	)
	exec := NewKiroExecutor(&config.Config{})
	result, err := exec.ExecuteStream(t.Context(), kiroTestAuth(srv.URL), cliproxyexecutor.Request{
		Model:   "claude-opus-4.8",
		Payload: []byte(`{"model":"claude-opus-4.8","max_tokens":2000,"stream":true,"thinking":{"type":"adaptive"},"output_config":{"effort":"high"},"messages":[{"role":"user","content":"Hi"}]}`),
	}, cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatClaude, Stream: true})
	if err != nil {
		t.Fatalf("ExecuteStream() error = %v", err)
	}
	var all strings.Builder
	for chunk := range result.Chunks {
		if chunk.Err != nil {
			t.Fatalf("stream error: %v", chunk.Err)
		}
		all.Write(chunk.Payload)
	}
	got := all.String()
	for _, want := range []string{"event: message_start", `"thinking":"thinking..."`, `"text":"Done"`, `"stop_reason":"end_turn"`, "event: message_stop"} {
		if !strings.Contains(got, want) {
			t.Fatalf("stream missing %s:\n%s", want, got)
		}
	}
	extra := ojson.GetBytes(rec.bodies[0], "conversationState.currentMessage.userInputMessage.additionalModelRequestFields")
	if extra.Get("thinking.type").String() != "adaptive" || extra.Get("output_config.effort").String() != "high" {
		t.Fatalf("reasoning fields = %s", extra.Raw)
	}
}

// Payload rules must be the final semantic barrier: they run on the final Kiro
// body and nothing afterwards may overwrite the configured values.
func TestKiroExecutorPayloadRulesAreFinalBarrier(t *testing.T) {
	srv, rec := newKiroTestServer(t, http.StatusOK, kiroFrame("assistantResponseEvent", `{"content":"ok"}`))
	cfg := &config.Config{}
	cfg.Payload.Override = []config.PayloadRule{{
		Models: []config.PayloadModelRule{{Name: "claude-opus-4.8", Protocol: "kiro"}},
		Params: map[string]any{
			"conversationState.currentMessage.userInputMessage.additionalModelRequestFields.output_config.effort": "max",
			"conversationState.chatTriggerType": "INLINE",
		},
	}}
	exec := NewKiroExecutor(cfg)
	for _, stream := range []bool{false, true} {
		req := cliproxyexecutor.Request{
			Model:   "claude-opus-4.8",
			Payload: []byte(`{"model":"claude-opus-4.8","max_tokens":2000,"thinking":{"type":"adaptive"},"output_config":{"effort":"low"},"messages":[{"role":"user","content":"Hi"}]}`),
		}
		opts := cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatClaude, Stream: stream}
		if stream {
			result, err := exec.ExecuteStream(t.Context(), kiroTestAuth(srv.URL), req, opts)
			if err != nil {
				t.Fatal(err)
			}
			for range result.Chunks {
			}
		} else if _, err := exec.Execute(t.Context(), kiroTestAuth(srv.URL), req, opts); err != nil {
			t.Fatal(err)
		}
		body := rec.bodies[len(rec.bodies)-1]
		if got := ojson.GetBytes(body, "conversationState.currentMessage.userInputMessage.additionalModelRequestFields.output_config.effort").String(); got != "max" {
			t.Fatalf("stream=%v effort = %q; body=%s", stream, got, body)
		}
		if got := ojson.GetBytes(body, "conversationState.chatTriggerType").String(); got != "INLINE" {
			t.Fatalf("stream=%v chatTriggerType = %q", stream, got)
		}
	}
}

func TestKiroExecutorInvalidTokenMapsTo401(t *testing.T) {
	srv, _ := newKiroTestServer(t, http.StatusForbidden)
	exec := NewKiroExecutor(&config.Config{})
	_, err := exec.Execute(t.Context(), kiroTestAuth(srv.URL), cliproxyexecutor.Request{
		Model:   "claude-sonnet-4.5",
		Payload: []byte(`{"model":"claude-sonnet-4.5","messages":[{"role":"user","content":"Hi"}]}`),
	}, cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatOpenAI})
	se, ok := err.(statusErr)
	if !ok || se.StatusCode() != http.StatusUnauthorized || !strings.Contains(se.Error(), "AccessDeniedException") {
		t.Fatalf("err = %#v", err)
	}
}

func TestKiroExecutorRejectsUnknownModel(t *testing.T) {
	exec := NewKiroExecutor(&config.Config{})
	_, err := exec.Execute(t.Context(), kiroTestAuth("http://127.0.0.1:1"), cliproxyexecutor.Request{
		Model:   "not-a-kiro-model",
		Payload: []byte(`{"messages":[{"role":"user","content":"Hi"}]}`),
	}, cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatOpenAI})
	if se, ok := err.(statusErr); !ok || se.StatusCode() != http.StatusBadRequest {
		t.Fatalf("err = %#v", err)
	}
}

func TestKiroHTTPErrorThrottleClassification(t *testing.T) {
	h := http.Header{}
	h.Set("x-amzn-ErrorType", "ThrottlingException:http://internal.amazon.com/coral/")
	burst, ok := kiroHTTPError(http.StatusTooManyRequests, h, []byte(`{"message":"Too many requests, please wait before trying again.","reason":null}`)).(statusErr)
	if !ok || !burst.IsTransientRateLimit() || burst.RetryAfter() == nil || *burst.RetryAfter() != kiroThrottleRetryAfter {
		t.Fatalf("burst throttle = %#v", burst)
	}
	quota, ok := kiroHTTPError(http.StatusTooManyRequests, h, []byte(`{"message":"You have reached the limit.","reason":"MONTHLY_REQUEST_COUNT"}`)).(statusErr)
	if !ok || quota.IsTransientRateLimit() || quota.StatusCode() != http.StatusTooManyRequests {
		t.Fatalf("quota throttle = %#v", quota)
	}
}

// Claude-format clients sending a level the non-Claude Kiro model does not
// list must be clamped instead of rejected.
func TestKiroExecutorClampsUnsupportedLevelForNonClaudeModel(t *testing.T) {
	srv, rec := newKiroTestServer(t, http.StatusOK, kiroFrame("assistantResponseEvent", `{"content":"ok"}`))
	exec := NewKiroExecutor(&config.Config{})
	_, err := exec.Execute(t.Context(), kiroTestAuth(srv.URL), cliproxyexecutor.Request{
		Model:   "kimi-k3",
		Payload: []byte(`{"model":"kimi-k3","max_tokens":2000,"thinking":{"type":"adaptive"},"output_config":{"effort":"medium"},"messages":[{"role":"user","content":"Hi"}]}`),
	}, cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatClaude})
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	effort := ojson.GetBytes(rec.bodies[0], "conversationState.currentMessage.userInputMessage.additionalModelRequestFields.reasoning.effort").String()
	if effort != "low" && effort != "high" {
		t.Fatalf("effort = %q; body=%s", effort, rec.bodies[0])
	}
}

func TestKiroExecutorProfileArnRouting(t *testing.T) {
	auth := &cliproxyauth.Auth{Metadata: map[string]any{"region": "eu-west-1", "profile_arn": "arn:aws:codewhisperer:eu-central-1:1:profile/X"}}
	if got := kiroChatURL(auth); got != "https://q.eu-central-1.amazonaws.com/generateAssistantResponse" {
		t.Fatalf("chat url = %s", got)
	}
	srv, rec := newKiroTestServer(t, http.StatusOK, kiroFrame("assistantResponseEvent", `{"content":"ok"}`))
	withArn := kiroTestAuth(srv.URL)
	withArn.Metadata["profile_arn"] = "arn:aws:codewhisperer:us-east-1:1:profile/X"
	if _, err := NewKiroExecutor(&config.Config{}).Execute(t.Context(), withArn, cliproxyexecutor.Request{
		Model:   "claude-sonnet-4.5",
		Payload: []byte(`{"model":"claude-sonnet-4.5","messages":[{"role":"user","content":"Hi"}]}`),
	}, cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatOpenAI}); err != nil {
		t.Fatal(err)
	}
	if got := ojson.GetBytes(rec.bodies[0], "profileArn").String(); got != "arn:aws:codewhisperer:us-east-1:1:profile/X" {
		t.Fatalf("profileArn = %q", got)
	}
}
