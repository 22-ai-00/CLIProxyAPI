package executor

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	traexauth "github.com/router-for-me/CLIProxyAPI/v8/internal/auth/traex"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	_ "github.com/router-for-me/CLIProxyAPI/v8/internal/thinking/provider/openai"
	_ "github.com/router-for-me/CLIProxyAPI/v8/internal/translator"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func testTraexAuth(baseURL string) *cliproxyauth.Auth {
	return &cliproxyauth.Auth{
		ID:       "traex-test.json",
		Provider: traexauth.ProviderKey,
		Metadata: map[string]any{
			"type":                      traexauth.ProviderKey,
			traexauth.KeyAccessToken:    "jwt-test-token",
			traexauth.KeyCredentialKind: traexauth.DefaultCredentialKind,
			traexauth.KeyRegion:         traexauth.DefaultRegion,
			traexauth.KeyBaseURL:        baseURL,
		},
	}
}

func TestTraexExecutorExecuteOpenAI(t *testing.T) {
	var capturedBody []byte
	var gotAuth, gotAppID, gotVer, gotFn, gotTrace string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != traexauth.ChatEndpointPath {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		gotAuth = r.Header.Get("Authorization")
		gotAppID = r.Header.Get("X-App-Id")
		gotVer = r.Header.Get("X-IDE-Version-Code")
		gotFn = r.Header.Get("X-IDE-Function")
		gotTrace = r.Header.Get("x-flow-traceparent")
		capturedBody, _ = io.ReadAll(r.Body)

		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, strings.Join([]string{
			"event: progress_notice",
			"data: ;Processing",
			"",
			"event: queue_begin",
			`data: {"queue_id":"q1"}`,
			"",
			"event: request_wait_in_queue",
			`data: {"position":3}`,
			"",
			"event: queue_end",
			`data: {"queue_id":"q1"}`,
			"",
			"event: output",
			`data: {"response":"","reasoning_content":"Thinking...","tool_calls":null}`,
			"",
			"event: output",
			`data: {"response":"OK","reasoning_content":null,"tool_calls":null}`,
			"",
			"event: token_usage",
			`data: {"prompt_tokens":50,"completion_tokens":10,"total_tokens":60,"cache_read_input_tokens":20,"reasoning_tokens":8}`,
			"",
			"event: done",
			`data: {"finish_reason":"stop"}`,
			"",
		}, "\n"))
	}))
	defer srv.Close()

	exec := NewTraexExecutor(&config.Config{})
	req := cliproxyexecutor.Request{
		Model:   "seed-code-ultrafast(high)",
		Payload: []byte(`{"model":"seed-code-ultrafast(high)","messages":[{"role":"user","content":"Say OK"}]}`),
	}
	opts := cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatOpenAI}

	resp, err := exec.Execute(context.Background(), testTraexAuth(srv.URL), req, opts)
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	if gotAuth != "Cloud-CLI-JWT jwt-test-token" || gotAppID != traexauth.DefaultAppID || gotVer != traexauth.DefaultVersionCode || gotFn != traexauth.DefaultFunction {
		t.Fatalf("unexpected headers: auth=%q appID=%q ver=%q fn=%q", gotAuth, gotAppID, gotVer, gotFn)
	}
	if !strings.HasPrefix(gotTrace, "00-") {
		t.Fatalf("expected W3C traceparent header, got %q", gotTrace)
	}
	if ojson.GetBytes(capturedBody, "config_name").String() != "Doubao-Seed-Code-UltraFast" ||
		ojson.GetBytes(capturedBody, "model_name").String() != "Doubao-Seed-Code-UltraFast__dev" ||
		ojson.GetBytes(capturedBody, "reasoning_effort").String() != "high" {
		t.Fatalf("unexpected upstream body: %s", capturedBody)
	}

	root := ojson.ParseBytes(resp.Payload)
	if root.Get("choices.0.message.content").String() != "OK" {
		t.Fatalf("content = %q, body=%s", root.Get("choices.0.message.content").String(), resp.Payload)
	}
	if root.Get("choices.0.message.reasoning_content").String() != "Thinking..." {
		t.Fatalf("reasoning_content = %q", root.Get("choices.0.message.reasoning_content").String())
	}
	if root.Get("usage.prompt_tokens").Int() != 50 || root.Get("usage.completion_tokens").Int() != 10 || root.Get("usage.prompt_tokens_details.cached_tokens").Int() != 20 {
		t.Fatalf("usage mismatch: %s", root.Get("usage").Raw)
	}
}

func TestTraexExecutorStreamClaudeProtocol(t *testing.T) {
	var capturedBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, strings.Join([]string{
			"event: output",
			`data: {"response":"","reasoning_content":"Check tool","tool_calls":null}`,
			"",
			"event: output",
			`data: {"response":"","reasoning_content":null,"tool_calls":[{"index":0,"id":"call_1","type":"function","function_call":{"name":"get_weather","arguments":""}}]}`,
			"",
			"event: output",
			`data: {"response":"","reasoning_content":null,"tool_calls":[{"index":0,"id":"","type":"","function_call":{"name":"","arguments":"{\"city\":\"Tokyo\"}"}}]}`,
			"",
			"event: token_usage",
			`data: {"prompt_tokens":120,"completion_tokens":30,"total_tokens":150,"cache_read_input_tokens":0,"reasoning_tokens":5}`,
			"",
			"event: done",
			`data: {"finish_reason":"tool_calls"}`,
			"",
		}, "\n"))
	}))
	defer srv.Close()

	exec := NewTraexExecutor(&config.Config{})
	claudeReq := []byte(`{
		"model": "seed-code-ultrafast-max",
		"stream": true,
		"max_tokens": 1024,
		"system": "Use tools.",
		"messages": [{"role": "user", "content": "Weather in Tokyo?"}],
		"tools": [{"name": "get_weather", "description": "Weather lookup", "input_schema": {"type": "object", "properties": {"city": {"type": "string"}}, "required": ["city"]}}]
	}`)
	req := cliproxyexecutor.Request{Model: "seed-code-ultrafast-max", Payload: claudeReq}
	opts := cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatClaude, OriginalRequest: claudeReq, Stream: true}

	res, err := exec.ExecuteStream(context.Background(), testTraexAuth(srv.URL), req, opts)
	if err != nil {
		t.Fatalf("ExecuteStream failed: %v", err)
	}
	var all strings.Builder
	for chunk := range res.Chunks {
		if chunk.Err != nil {
			t.Fatalf("stream chunk error: %v", chunk.Err)
		}
		all.Write(chunk.Payload)
	}

	// Verify max variant model_name and JSON-stringified tool parameters.
	if ojson.GetBytes(capturedBody, "model_name").String() != "Doubao-Seed-Code-UltraFast__max" {
		t.Fatalf("model_name = %q", ojson.GetBytes(capturedBody, "model_name").String())
	}
	if ojson.GetBytes(capturedBody, "tools.0.function.parameters").Type != ojson.String {
		t.Fatalf("tools.0.function.parameters must be a JSON string: %s", capturedBody)
	}

	streamText := all.String()
	for _, want := range []string{"thinking_delta", "Check tool", "tool_use", "get_weather", "Tokyo", "message_stop"} {
		if !strings.Contains(streamText, want) {
			t.Fatalf("Claude stream missing %q:\n%s", want, streamText)
		}
	}
}

func TestTraexExecutorExecuteClaudeAndOpenAIResponsesStream(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, strings.Join([]string{
			"event: output",
			`data: {"response":"","reasoning_content":"Plan step","tool_calls":null}`,
			"",
			"event: output",
			`data: {"response":"Done.","reasoning_content":null,"tool_calls":null}`,
			"",
			"event: token_usage",
			`data: {"prompt_tokens":30,"completion_tokens":8,"total_tokens":38,"cache_read_input_tokens":0,"reasoning_tokens":4}`,
			"",
			"event: done",
			`data: {"finish_reason":"stop"}`,
			"",
		}, "\n"))
	}))
	defer srv.Close()

	exec := NewTraexExecutor(&config.Config{})

	// 1. Non-streaming Claude Messages
	claudeReq := []byte(`{"model":"deepseek-v4.1-flash-1214","max_tokens":256,"messages":[{"role":"user","content":"Say Done."}]}`)
	resp, err := exec.Execute(context.Background(), testTraexAuth(srv.URL),
		cliproxyexecutor.Request{Model: "deepseek-v4.1-flash-1214", Payload: claudeReq},
		cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatClaude, OriginalRequest: claudeReq})
	if err != nil {
		t.Fatalf("Claude Execute failed: %v", err)
	}
	if !strings.Contains(string(resp.Payload), `"Done."`) || !strings.Contains(string(resp.Payload), `"Plan step"`) {
		t.Fatalf("Claude non-stream payload mismatch: %s", resp.Payload)
	}

	// 2. Streaming OpenAI Responses API
	responsesReq := []byte(`{"model":"deepseek-v4.1-flash-1214","stream":true,"input":"Say Done."}`)
	res, err := exec.ExecuteStream(context.Background(), testTraexAuth(srv.URL),
		cliproxyexecutor.Request{Model: "deepseek-v4.1-flash-1214", Payload: responsesReq},
		cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, OriginalRequest: responsesReq, Stream: true})
	if err != nil {
		t.Fatalf("OpenAI Responses ExecuteStream failed: %v", err)
	}
	var buf strings.Builder
	for ch := range res.Chunks {
		if ch.Err != nil {
			t.Fatalf("Responses stream chunk err: %v", ch.Err)
		}
		buf.Write(ch.Payload)
	}
	out := buf.String()
	for _, want := range []string{"response.created", "Done.", "response.completed"} {
		if !strings.Contains(out, want) {
			t.Fatalf("OpenAI Responses stream missing %q:\n%s", want, out)
		}
	}
}

func TestTraexExecutorPayloadBarrier(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(map[bool]string{false: "execute", true: "stream"}[stream], func(t *testing.T) {
			captured := make(chan []byte, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				captured <- b
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "event: output\ndata: {\"response\":\"ok\"}\n\nevent: done\ndata: {\"finish_reason\":\"stop\"}\n\n")
			}))
			defer srv.Close()

			cfg := &config.Config{
				Payload: config.PayloadConfig{
					Override: []config.PayloadRule{{
						Models: []config.PayloadModelRule{{Name: "seed-*", Protocol: traexPayloadProtocol}},
						Params: map[string]any{"max_tokens": 777, "function": "custom_fn"},
					}},
					Filter: []config.PayloadFilterRule{{
						Models: []config.PayloadModelRule{{Name: "seed-*", Protocol: traexPayloadProtocol}},
						Params: []string{"user_input"},
					}},
				},
			}
			exec := NewTraexExecutor(cfg)
			req := cliproxyexecutor.Request{
				Model:   "seed-code-ultrafast",
				Payload: []byte(`{"model":"seed-code-ultrafast","max_tokens":100,"messages":[{"role":"user","content":"hi"}]}`),
			}
			opts := cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatOpenAI, Stream: stream}
			if stream {
				res, err := exec.ExecuteStream(context.Background(), testTraexAuth(srv.URL), req, opts)
				if err != nil {
					t.Fatal(err)
				}
				for ch := range res.Chunks {
					if ch.Err != nil {
						t.Fatal(ch.Err)
					}
				}
			} else if _, err := exec.Execute(context.Background(), testTraexAuth(srv.URL), req, opts); err != nil {
				t.Fatal(err)
			}

			wire := <-captured
			if ojson.GetBytes(wire, "max_tokens").Int() != 777 {
				t.Fatalf("payload override max_tokens failed: %s", wire)
			}
			if ojson.GetBytes(wire, "function").String() != "custom_fn" {
				t.Fatalf("payload override function failed: %s", wire)
			}
			if ojson.GetBytes(wire, "user_input").Exists() {
				t.Fatalf("payload filter user_input was not honored: %s", wire)
			}
		})
	}
}

func TestTraexExecutorDynamicMetadataModelAndErrors(t *testing.T) {
	var capturedBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: error\ndata: {\"code\":4050,\"message\":\"queue full\"}\n\n")
	}))
	defer srv.Close()

	auth := testTraexAuth(srv.URL)
	auth.Metadata[traexauth.KeyModels] = []any{
		map[string]any{
			"id":          "future-seed-9",
			"config_name": "Future-Seed-9",
			"model_name":  "Future-Seed-9__dev",
		},
	}

	exec := NewTraexExecutor(&config.Config{})
	req := cliproxyexecutor.Request{
		Model:   "future-seed-9",
		Payload: []byte(`{"model":"future-seed-9","messages":[{"role":"user","content":"hi"}]}`),
	}
	_, err := exec.Execute(context.Background(), auth, req, cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatOpenAI})
	if err == nil {
		t.Fatal("expected error for SSE 4050")
	}
	var se statusErr
	if !errors.As(err, &se) || se.code != http.StatusTooManyRequests {
		t.Fatalf("got err=%v, want status 429", err)
	}
	if ojson.GetBytes(capturedBody, "config_name").String() != "Future-Seed-9" ||
		ojson.GetBytes(capturedBody, "model_name").String() != "Future-Seed-9__dev" {
		t.Fatalf("dynamic model resolution failed: %s", capturedBody)
	}

	// Unsupported model returns 400.
	_, errUnsupported := exec.Execute(context.Background(), testTraexAuth(srv.URL), cliproxyexecutor.Request{
		Model:   "unknown-model-xyz",
		Payload: []byte(`{"messages":[{"role":"user","content":"hi"}]}`),
	}, cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatOpenAI})
	if !errors.As(errUnsupported, &se) || se.code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unsupported model, got %v", errUnsupported)
	}
}

func TestTraexExecutorRefreshSSHAndSourceFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == traexauth.ModelsEndpointPath {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"config_info_list":[{"config_name":"Doubao-Seed-Code-UltraFast","config_switch":true,"display_config":{"display_name":"Seed-Code-UltraFast","multimodal":true,"model_capability":"reasoning_model"},"model_detail_list":[{"model_name":"Doubao-Seed-Code-UltraFast__dev","max_tokens":32000}]}]}`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	origFn := traexCodebaseAuthFunc
	defer func() { traexCodebaseAuthFunc = origFn }()

	// 1. Refresh via Codebase Git SSH succeeds and syncs models.
	traexCodebaseAuthFunc = func(context.Context) (*traexauth.ImportedAccount, error) {
		return &traexauth.ImportedAccount{
			AccessToken:    "fresh-ssh-jwt",
			UserID:         "tester",
			CredentialKind: traexauth.DefaultCredentialKind,
			ExpiresAt:      "2030-01-01T00:00:00Z",
		}, nil
	}
	exec := NewTraexExecutor(&config.Config{})
	auth := testTraexAuth(srv.URL)
	refreshed, err := exec.Refresh(context.Background(), auth)
	if err != nil {
		t.Fatalf("Refresh via SSH failed: %v", err)
	}
	if refreshed.Metadata[traexauth.KeyAccessToken] != "fresh-ssh-jwt" {
		t.Fatalf("access_token not updated: %v", refreshed.Metadata[traexauth.KeyAccessToken])
	}
	if refreshed.Metadata[traexauth.KeyEmail] != "tester" {
		t.Fatalf("email not populated from user_id: %v", refreshed.Metadata[traexauth.KeyEmail])
	}
	if refreshed.Metadata[traexauth.KeyModels] == nil {
		t.Fatal("expected models to be synced during Refresh")
	}

	// 2. When SSH fails, fallback reloads source_auth_path if it holds a newer token.
	traexCodebaseAuthFunc = func(context.Context) (*traexauth.ImportedAccount, error) {
		return nil, errors.New("ssh unavailable")
	}
	tmpDir := t.TempDir()
	srcFile := filepath.Join(tmpDir, "auth.json")
	if errWrite := os.WriteFile(srcFile, []byte(`{"auth_mode":"trae","trae":{"access_token":"reloaded-file-jwt","user_id":"tester","expires_at":"2031-01-01T00:00:00Z","region":"CN"}}`), 0o600); errWrite != nil {
		t.Fatal(errWrite)
	}
	auth2 := testTraexAuth(srv.URL)
	auth2.Metadata[traexauth.KeySourceAuthPath] = srcFile
	refreshed2, err2 := exec.Refresh(context.Background(), auth2)
	if err2 != nil {
		t.Fatalf("Refresh via file fallback failed: %v", err2)
	}
	if refreshed2.Metadata[traexauth.KeyAccessToken] != "reloaded-file-jwt" {
		t.Fatalf("fallback token not loaded: %v", refreshed2.Metadata[traexauth.KeyAccessToken])
	}

	// 3. Multi-account source_auth_path matches by user_id before falling back to index 0.
	multiFile := filepath.Join(tmpDir, "multi_auth.json")
	if errWrite := os.WriteFile(multiFile, []byte(`[
		{"access_token":"alice-fresh-jwt","user_id":"alice","region":"CN"},
		{"access_token":"bob-fresh-jwt","user_id":"bob","region":"CN"}
	]`), 0o600); errWrite != nil {
		t.Fatal(errWrite)
	}
	authBob := testTraexAuth(srv.URL)
	authBob.Metadata[traexauth.KeyUserID] = "bob"
	authBob.Metadata[traexauth.KeyEmail] = "bob"
	authBob.Metadata[traexauth.KeySourceAuthPath] = multiFile
	refreshedBob, errBob := exec.Refresh(context.Background(), authBob)
	if errBob != nil {
		t.Fatalf("Refresh via multi-account fallback for bob failed: %v", errBob)
	}
	if refreshedBob.Metadata[traexauth.KeyAccessToken] != "bob-fresh-jwt" || refreshedBob.Metadata[traexauth.KeyUserID] != "bob" {
		t.Fatalf("expected bob token from multi-account fallback, got token=%v user=%v",
			refreshedBob.Metadata[traexauth.KeyAccessToken], refreshedBob.Metadata[traexauth.KeyUserID])
	}

	// 4. If bob's token in multi-account file is unchanged, do NOT fall back to alice at index 0.
	authBobUnchanged := testTraexAuth(srv.URL)
	authBobUnchanged.Metadata[traexauth.KeyAccessToken] = "bob-fresh-jwt"
	authBobUnchanged.Metadata[traexauth.KeyUserID] = "bob"
	authBobUnchanged.Metadata[traexauth.KeySourceAuthPath] = multiFile
	if _, errUnchanged := exec.Refresh(context.Background(), authBobUnchanged); errUnchanged == nil {
		t.Fatal("expected error when SSH fails and matching user's token in source_auth_path is unchanged")
	}

	// 5. If user_id is not present in multi-account file, fall back to index 0.
	authOther := testTraexAuth(srv.URL)
	authOther.Metadata[traexauth.KeyUserID] = "charlie"
	authOther.Metadata[traexauth.KeySourceAuthPath] = multiFile
	refreshedOther, errOther := exec.Refresh(context.Background(), authOther)
	if errOther != nil {
		t.Fatalf("Refresh fallback to index 0 failed: %v", errOther)
	}
	if refreshedOther.Metadata[traexauth.KeyAccessToken] != "alice-fresh-jwt" {
		t.Fatalf("expected fallback to index 0 token, got %v", refreshedOther.Metadata[traexauth.KeyAccessToken])
	}
}

func TestTraexExecutorCountTokens(t *testing.T) {
	exec := NewTraexExecutor(&config.Config{})
	resp, err := exec.CountTokens(context.Background(), nil, cliproxyexecutor.Request{
		Model:   "seed-code-ultrafast",
		Payload: []byte(`{"model":"seed-code-ultrafast","messages":[{"role":"user","content":"hello world"}]}`),
	}, cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatOpenAI})
	if err != nil {
		t.Fatalf("CountTokens failed: %v", err)
	}
	if ojson.GetBytes(resp.Payload, "total_tokens").Int() <= 0 {
		t.Fatalf("expected positive token count, got %s", resp.Payload)
	}
}
