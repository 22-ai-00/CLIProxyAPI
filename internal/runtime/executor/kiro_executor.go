package executor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	kiroauth "github.com/router-for-me/CLIProxyAPI/v8/internal/auth/kiro"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/thinking"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/util"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
	log "github.com/sirupsen/logrus"
)

// kiroPayloadProtocol is the payload-rule protocol name for Kiro requests.
const kiroPayloadProtocol = "kiro"

// KiroExecutor sends requests to the Kiro (Amazon Q Developer) chat backend.
// Client payloads are translated to Claude Messages first, then converted to
// the Kiro conversationState wire format; responses are converted back into
// Claude events and translated to the client format.
type KiroExecutor struct {
	cfg *config.Config
}

// NewKiroExecutor creates a Kiro executor.
func NewKiroExecutor(cfg *config.Config) *KiroExecutor { return &KiroExecutor{cfg: cfg} }

// Identifier returns the executor identifier.
func (e *KiroExecutor) Identifier() string { return kiroauth.ProviderKey }

// RequestToFormat reports Claude as the intermediate upstream format.
func (e *KiroExecutor) RequestToFormat(cliproxyexecutor.Request, cliproxyexecutor.Options) sdktranslator.Format {
	return sdktranslator.FormatClaude
}

// PrepareRequest injects Kiro credentials into an outgoing HTTP request.
func (e *KiroExecutor) PrepareRequest(req *http.Request, auth *cliproxyauth.Auth) error {
	if req == nil {
		return nil
	}
	if token := kiroMetaString(auth, kiroauth.KeyAccessToken, "accessToken"); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	var attrs map[string]string
	if auth != nil {
		attrs = auth.Attributes
	}
	util.ApplyCustomHeadersFromAttrs(req, attrs)
	return nil
}

// HttpRequest injects Kiro credentials into req and executes it.
func (e *KiroExecutor) HttpRequest(ctx context.Context, auth *cliproxyauth.Auth, req *http.Request) (*http.Response, error) {
	if req == nil {
		return nil, fmt.Errorf("kiro executor: request is nil")
	}
	if ctx == nil {
		ctx = req.Context()
	}
	httpReq := req.WithContext(ctx)
	if err := e.PrepareRequest(httpReq, auth); err != nil {
		return nil, err
	}
	return helps.NewProxyAwareHTTPClient(ctx, e.cfg, auth, 0).Do(httpReq)
}

// kiroPrepared holds the request bodies produced for one call.
type kiroPrepared struct {
	claudeBody []byte
	kiroBody   []byte
	spec       registry.KiroModelSpec
}

// prepare translates the client payload to Claude, applies thinking, converts
// it to the Kiro wire format and finally applies user payload rules once.
func (e *KiroExecutor) prepare(ctx context.Context, auth *cliproxyauth.Auth, req cliproxyexecutor.Request, opts cliproxyexecutor.Options, baseModel string, stream bool) (*kiroPrepared, error) {
	spec, ok := registry.LookupKiroModel(baseModel)
	if !ok {
		return nil, statusErr{code: http.StatusBadRequest, msg: fmt.Sprintf("kiro: unsupported model %q", baseModel)}
	}
	from, to := opts.SourceFormat, sdktranslator.FormatClaude
	originalSource := req.Payload
	if len(opts.OriginalRequest) > 0 {
		originalSource = opts.OriginalRequest
	}
	originalTranslated := helps.TranslateRequestWithCodexMultiAgentV2(ctx, opts.Headers, e.cfg, from, to, baseModel, bytes.Clone(originalSource), stream)
	body, err := helps.TranslateRequestReturningError(ctx, opts.Headers, e.cfg, from, to, baseModel, bytes.Clone(req.Payload), stream, false)
	if err != nil {
		return nil, err
	}
	doc := ojson.NewDoc(body)
	if err = doc.Set("model", baseModel); err != nil {
		return nil, fmt.Errorf("kiro executor: set model: %w", err)
	}
	if err = helps.ApplyRequestThinkingWithModelInfoDoc(doc, req, opts, from.String(), to.String(), e.Identifier(), registry.LookupKiroModelInfo(baseModel)); err != nil {
		return nil, err
	}
	claudeBody := doc.Bytes()

	conversationID := uuid.NewString()
	kiroBody, err := helps.BuildKiroRequest(claudeBody, spec, conversationID)
	if err != nil {
		return nil, statusErr{code: http.StatusBadRequest, msg: err.Error()}
	}
	originalKiro, errOriginal := helps.BuildKiroRequest(originalTranslated, spec, conversationID)
	if errOriginal != nil {
		originalKiro = kiroBody
	}
	kiroDoc := ojson.NewDoc(kiroBody)
	if profileArn := kiroMetaString(auth, kiroauth.KeyProfileArn, "profileArn"); profileArn != "" {
		if err = kiroDoc.Set("profileArn", profileArn); err != nil {
			return nil, fmt.Errorf("kiro executor: set profileArn: %w", err)
		}
	}
	// Payload rules are the final semantic barrier and run on the Kiro body.
	helps.ApplyPayloadConfigWithRequestDoc(e.cfg, baseModel, kiroPayloadProtocol, from.String(), "", kiroDoc, originalKiro,
		helps.PayloadRequestedModel(opts, req.Model), helps.PayloadRequestPath(opts), opts.Headers)
	return &kiroPrepared{claudeBody: claudeBody, kiroBody: kiroDoc.Bytes(), spec: spec}, nil
}

// send posts the Kiro body and returns the response for a 2xx status.
func (e *KiroExecutor) send(ctx context.Context, auth *cliproxyauth.Auth, reporter *helps.UsageReporter, body []byte) (*http.Response, error) {
	url := kiroChatURL(auth)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/vnd.amazon.eventstream")
	if err = e.PrepareRequest(httpReq, auth); err != nil {
		return nil, err
	}
	var authID, authLabel, authType, authValue string
	if auth != nil {
		authID, authLabel = auth.ID, auth.Label
		authType, authValue = auth.AccountInfo()
	}
	helps.RecordAPIRequest(ctx, e.cfg, helps.UpstreamRequestLog{
		URL:       url,
		Method:    http.MethodPost,
		Headers:   httpReq.Header.Clone(),
		Body:      body,
		Provider:  e.Identifier(),
		AuthID:    authID,
		AuthLabel: authLabel,
		AuthType:  authType,
		AuthValue: authValue,
	})
	httpClient := reporter.TrackHTTPClient(helps.NewProxyAwareHTTPClient(ctx, e.cfg, auth, 0))
	httpResp, err := httpClient.Do(httpReq)
	if err != nil {
		helps.RecordAPIResponseError(ctx, e.cfg, err)
		return nil, err
	}
	helps.RecordAPIResponseMetadata(ctx, e.cfg, httpResp.StatusCode, httpResp.Header.Clone())
	if httpResp.StatusCode >= 200 && httpResp.StatusCode < 300 {
		return httpResp, nil
	}
	b, _ := io.ReadAll(httpResp.Body)
	if errClose := httpResp.Body.Close(); errClose != nil {
		log.Errorf("kiro executor: close response body error: %v", errClose)
	}
	helps.AppendAPIResponseChunk(ctx, e.cfg, b)
	helps.LogWithRequestID(ctx).Debugf("kiro request error, status: %d, message: %s", httpResp.StatusCode, helps.SummarizeErrorBody(httpResp.Header.Get("Content-Type"), b))
	return nil, kiroHTTPError(httpResp.StatusCode, httpResp.Header, b)
}

// kiroHTTPError maps a Kiro HTTP failure to a status error. Invalid bearer
// tokens are reported as 401 so the auth manager refreshes the credential.
func kiroHTTPError(status int, header http.Header, body []byte) error {
	msg := strings.TrimSpace(string(body))
	errType := header.Get("x-amzn-ErrorType")
	if status == http.StatusForbidden {
		lower := strings.ToLower(msg)
		if strings.Contains(lower, "bearer token") || strings.Contains(lower, "token is invalid") || strings.Contains(lower, "expired") {
			status = http.StatusUnauthorized
		}
	}
	if i := strings.IndexByte(errType, ':'); i > 0 {
		errType = errType[:i]
	}
	if errType != "" {
		msg = errType + ": " + msg
	}
	if status == http.StatusTooManyRequests && kiroIsBurstThrottle(errType, body) {
		retryAfter := kiroThrottleRetryAfter
		return statusErr{code: status, msg: msg, retryAfter: &retryAfter, transientRateLimit: true}
	}
	return statusErr{code: status, msg: msg}
}

// kiroThrottleRetryAfter is the retry hint for short request-rate throttling.
const kiroThrottleRetryAfter = 3 * time.Second

// kiroIsBurstThrottle reports a request-rate ThrottlingException that is not
// caused by exhausted account quota (which Kiro reports with a quota reason).
func kiroIsBurstThrottle(errType string, body []byte) bool {
	if errType != "" && errType != "ThrottlingException" {
		return false
	}
	reason := strings.ToUpper(ojson.GetBytes(body, "reason").String())
	if strings.Contains(reason, "QUOTA") || strings.Contains(reason, "MONTHLY") || strings.Contains(reason, "LIMIT") {
		return false
	}
	return strings.Contains(strings.ToLower(ojson.GetBytes(body, "message").String()), "too many requests")
}

// kiroStreamError converts an in-stream failure into a status error.
func kiroStreamError(err error) error {
	var upstream *helps.KiroUpstreamError
	if errors.As(err, &upstream) {
		if upstream.Status == http.StatusTooManyRequests && kiroIsBurstThrottle(upstream.Type, []byte(`{"message":`+strconv.Quote(upstream.Message)+`}`)) {
			retryAfter := kiroThrottleRetryAfter
			return statusErr{code: upstream.Status, msg: upstream.Error(), retryAfter: &retryAfter, transientRateLimit: true}
		}
		return statusErr{code: upstream.Status, msg: upstream.Error()}
	}
	return statusErr{code: http.StatusBadGateway, msg: err.Error(), streamTruncated: true}
}

// Execute performs a non-streaming request.
func (e *KiroExecutor) Execute(ctx context.Context, auth *cliproxyauth.Auth, req cliproxyexecutor.Request, opts cliproxyexecutor.Options) (resp cliproxyexecutor.Response, err error) {
	responseFormat := cliproxyexecutor.ResponseFormatOrSource(opts)
	baseModel := thinking.ParseSuffix(req.Model).ModelName
	reporter := helps.NewExecutorUsageReporter(ctx, e, baseModel, auth)
	defer reporter.TrackFailure(ctx, &err)

	prepared, err := e.prepare(ctx, auth, req, opts, baseModel, false)
	if err != nil {
		return resp, err
	}
	reporter.SetUpstreamModel(prepared.spec.UpstreamID)
	reporter.SetTranslatedReasoningEffort(prepared.claudeBody, sdktranslator.FormatClaude.String())
	httpResp, err := e.send(ctx, auth, reporter, prepared.kiroBody)
	if err != nil {
		return resp, err
	}
	defer func() {
		if errClose := httpResp.Body.Close(); errClose != nil {
			log.Errorf("kiro executor: close response body error: %v", errClose)
		}
	}()

	conv := helps.NewKiroClaudeConverter(baseModel, prepared.spec.ContextLength)
	conv.SetInputTokenEstimate(int64(len(prepared.claudeBody) / 4))
	reader := helps.NewKiroEventReader(httpResp.Body)
	for {
		ev, errNext := reader.Next()
		if errors.Is(errNext, io.EOF) {
			break
		}
		if errNext == nil {
			_, errNext = conv.Handle(ev)
		}
		if errNext != nil {
			helps.RecordAPIResponseError(ctx, e.cfg, errNext)
			return resp, kiroStreamError(errNext)
		}
	}
	conv.Finish()
	data := conv.Message()
	helps.AppendAPIResponseChunk(ctx, e.cfg, data)

	var param any
	out := sdktranslator.TranslateNonStream(ctx, sdktranslator.FormatClaude, responseFormat, req.Model, helps.ApplyPatchOriginalRequest(req, opts), prepared.claudeBody, data, &param)
	if helps.ApplyPatchTranslationError(param) != nil || len(out) == 0 {
		return cliproxyexecutor.Response{}, statusErr{code: http.StatusBadGateway, msg: helps.ApplyPatchUpstreamErrorMessage}
	}
	reporter.Publish(ctx, helps.ParseClaudeUsage(data))
	if responseFormat == sdktranslator.FormatOpenAIResponse {
		out = helps.EnsureResponsesUsageDetails(out)
	}
	return cliproxyexecutor.Response{Payload: out, Headers: httpResp.Header.Clone()}, nil
}

// ExecuteStream performs a streaming request.
func (e *KiroExecutor) ExecuteStream(ctx context.Context, auth *cliproxyauth.Auth, req cliproxyexecutor.Request, opts cliproxyexecutor.Options) (_ *cliproxyexecutor.StreamResult, err error) {
	responseFormat := cliproxyexecutor.ResponseFormatOrSource(opts)
	to := sdktranslator.FormatClaude
	baseModel := thinking.ParseSuffix(req.Model).ModelName
	reporter := helps.NewExecutorUsageReporter(ctx, e, baseModel, auth)
	defer reporter.TrackFailure(ctx, &err)

	prepared, err := e.prepare(ctx, auth, req, opts, baseModel, true)
	if err != nil {
		return nil, err
	}
	reporter.SetUpstreamModel(prepared.spec.UpstreamID)
	reporter.SetTranslatedReasoningEffort(prepared.claudeBody, to.String())
	httpResp, err := e.send(ctx, auth, reporter, prepared.kiroBody)
	if err != nil {
		return nil, err
	}

	out := make(chan cliproxyexecutor.StreamChunk)
	go func() {
		defer close(out)
		defer func() {
			if errClose := httpResp.Body.Close(); errClose != nil {
				log.Errorf("kiro executor: close response body error: %v", errClose)
			}
		}()
		var streamUsage helps.StreamUsageBuffer
		defer streamUsage.Publish(ctx, reporter)
		var param any
		origReq := helps.ApplyPatchOriginalRequest(req, opts)
		helps.InitializeApplyPatchStream(ctx, to, responseFormat, req.Model, origReq, prepared.claudeBody, &param)
		applyPatchErr := statusErr{code: http.StatusBadGateway, msg: helps.ApplyPatchUpstreamErrorMessage}

		// emit forwards Claude SSE events, translating them when the client
		// format differs. It returns false when the stream must stop.
		emit := func(events [][]byte) bool {
			for _, event := range events {
				helps.AppendAPIResponseChunk(ctx, e.cfg, event)
				if responseFormat == to {
					for _, line := range bytes.Split(event, []byte("\n")) {
						streamUsage.ObserveClaudeStream(line)
					}
					select {
					case out <- cliproxyexecutor.StreamChunk{Payload: event}:
					case <-ctx.Done():
						return false
					}
					continue
				}
				for _, line := range bytes.Split(event, []byte("\n")) {
					if len(line) == 0 {
						continue
					}
					streamUsage.ObserveClaudeStream(line)
					chunks := sdktranslator.TranslateStream(ctx, to, responseFormat, req.Model, origReq, prepared.claudeBody, bytes.Clone(line), &param)
					helps.RecordApplyPatchStreamFailure(ctx, param, reporter, applyPatchErr)
					if responseFormat == sdktranslator.FormatOpenAIResponse && helps.ApplyPatchTranslationError(param) == nil {
						for i := range chunks {
							chunks[i] = helps.EnsureResponsesUsageDetails(chunks[i])
						}
					}
					for i := range chunks {
						select {
						case out <- cliproxyexecutor.StreamChunk{Payload: chunks[i]}:
						case <-ctx.Done():
							return false
						}
					}
					if helps.StopApplyPatchStream(ctx, param, reporter, out, applyPatchErr) {
						return false
					}
				}
			}
			return true
		}

		conv := helps.NewKiroClaudeConverter(baseModel, prepared.spec.ContextLength)
		conv.SetInputTokenEstimate(int64(len(prepared.claudeBody) / 4))
		reader := helps.NewKiroEventReader(httpResp.Body)
		for {
			ev, errNext := reader.Next()
			if errors.Is(errNext, io.EOF) {
				break
			}
			var events [][]byte
			if errNext == nil {
				events, errNext = conv.Handle(ev)
			}
			if errNext != nil {
				helps.RecordAPIResponseError(ctx, e.cfg, errNext)
				failure := kiroStreamError(errNext)
				if !streamUsage.PublishFailure(ctx, reporter, failure) {
					reporter.PublishFailure(ctx, failure)
				}
				select {
				case out <- cliproxyexecutor.StreamChunk{Err: failure}:
				case <-ctx.Done():
				}
				return
			}
			if !emit(events) {
				return
			}
		}
		if ctx.Err() != nil {
			return
		}
		if !emit(conv.Finish()) {
			return
		}
		helps.EndApplyPatchStream(ctx, param, reporter, out, applyPatchErr)
	}()
	return &cliproxyexecutor.StreamResult{Headers: httpResp.Header.Clone(), Chunks: out}, nil
}

// CountTokens returns a local estimate because Kiro has no counting endpoint.
func (e *KiroExecutor) CountTokens(ctx context.Context, _ *cliproxyauth.Auth, req cliproxyexecutor.Request, opts cliproxyexecutor.Options) (cliproxyexecutor.Response, error) {
	baseModel := thinking.ParseSuffix(req.Model).ModelName
	body, err := helps.TranslateRequestReturningError(ctx, opts.Headers, e.cfg, opts.SourceFormat, sdktranslator.FormatClaude, baseModel, bytes.Clone(req.Payload), false, false)
	if err != nil {
		return cliproxyexecutor.Response{}, err
	}
	count := int64(len(body)/4) + 1
	responseFormat := cliproxyexecutor.ResponseFormatOrSource(opts)
	out := sdktranslator.TranslateTokenCount(ctx, sdktranslator.FormatClaude, responseFormat, count, []byte(fmt.Sprintf(`{"input_tokens":%d}`, count)))
	return cliproxyexecutor.Response{Payload: out}, nil
}

// Refresh renews the access token through AWS SSO OIDC.
func (e *KiroExecutor) Refresh(ctx context.Context, auth *cliproxyauth.Auth) (*cliproxyauth.Auth, error) {
	if refreshed, handled, err := helps.RefreshAuthViaHome(ctx, e.cfg, auth); handled {
		return refreshed, err
	}
	if auth == nil {
		return nil, fmt.Errorf("kiro executor: auth is nil")
	}
	refreshToken := kiroMetaString(auth, kiroauth.KeyRefreshToken, "refreshToken")
	if refreshToken == "" {
		return auth, nil
	}
	client := helps.NewProxyAwareHTTPClient(ctx, e.cfg, auth, 30*time.Second)
	result, err := kiroauth.RefreshToken(ctx, client,
		kiroMetaString(auth, kiroauth.KeyRegion),
		kiroMetaString(auth, kiroauth.KeyClientID, "clientId"),
		kiroMetaString(auth, kiroauth.KeyClientSecret, "clientSecret"),
		refreshToken)
	if err != nil {
		var refreshErr *kiroauth.RefreshError
		if errors.As(err, &refreshErr) {
			status := refreshErr.Status
			if status == http.StatusBadRequest {
				// invalid_grant and similar responses mean the credential is unusable.
				status = http.StatusUnauthorized
			}
			return nil, statusErr{code: status, msg: refreshErr.Error()}
		}
		return nil, err
	}
	if auth.Metadata == nil {
		auth.Metadata = make(map[string]any)
	}
	auth.Metadata[kiroauth.KeyAccessToken] = result.AccessToken
	if result.RefreshToken != "" {
		auth.Metadata[kiroauth.KeyRefreshToken] = result.RefreshToken
	}
	auth.Metadata[kiroauth.KeyExpired] = result.ExpiresAt.Format(time.RFC3339)
	auth.Metadata["last_refresh"] = time.Now().Format(time.RFC3339)
	return auth, nil
}

// kiroChatURL resolves the chat endpoint; a base_url attribute or metadata
// value overrides the regional AWS endpoint.
func kiroChatURL(auth *cliproxyauth.Auth) string {
	base := ""
	if auth != nil && auth.Attributes != nil {
		base = strings.TrimSpace(auth.Attributes["base_url"])
	}
	if base == "" {
		base = kiroMetaString(auth, "base_url")
	}
	if base != "" {
		return strings.TrimRight(base, "/") + "/generateAssistantResponse"
	}
	return kiroauth.ChatURL(kiroauth.ChatRegion(kiroMetaString(auth, kiroauth.KeyProfileArn, "profileArn")))
}

// kiroMetaString returns the first non-empty string metadata value.
func kiroMetaString(auth *cliproxyauth.Auth, keys ...string) string {
	if auth == nil || auth.Metadata == nil {
		return ""
	}
	for _, k := range keys {
		if v, ok := auth.Metadata[k].(string); ok {
			if s := strings.TrimSpace(v); s != "" {
				return s
			}
		}
	}
	return ""
}
