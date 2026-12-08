package executor

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	traexauth "github.com/router-for-me/CLIProxyAPI/v8/internal/auth/traex"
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

// traexPayloadProtocol is the payload-rule protocol name for TRAE CLI requests.
const traexPayloadProtocol = "traex"

// traexCodebaseAuthFunc is overridable in tests to avoid invoking git/ssh.
var traexCodebaseAuthFunc = traexauth.AuthenticateViaCodebaseGit

// TraexExecutor sends requests to the TRAE CLI (traex) raw chat gateway.
// Client payloads are translated to OpenAI Chat Completions first, converted
// into the TRAE llm_raw_chat request format, and streamed back as OpenAI
// chunks / message JSON for CLIProxyAPI's existing response translators.
type TraexExecutor struct {
	cfg *config.Config
}

// NewTraexExecutor creates a TRAE CLI executor.
func NewTraexExecutor(cfg *config.Config) *TraexExecutor { return &TraexExecutor{cfg: cfg} }

// Identifier returns the executor identifier.
func (e *TraexExecutor) Identifier() string { return traexauth.ProviderKey }

// RequestToFormat reports OpenAI Chat Completions as the intermediate upstream format.
func (e *TraexExecutor) RequestToFormat(cliproxyexecutor.Request, cliproxyexecutor.Options) sdktranslator.Format {
	return sdktranslator.FormatOpenAI
}

// PrepareRequest injects TRAE credentials and gateway headers into req.
func (e *TraexExecutor) PrepareRequest(req *http.Request, auth *cliproxyauth.Auth) error {
	if req == nil {
		return nil
	}
	token := traexMetaString(auth, traexauth.KeyAccessToken, "accessToken")
	credKind := traexMetaString(auth, traexauth.KeyCredentialKind, "credentialKind")
	if authHeader := traexauth.AuthorizationHeaderValue(credKind, token); authHeader != "" {
		req.Header.Set("Authorization", authHeader)
	}
	req.Header.Set("X-App-Id", traexAppID(auth))
	req.Header.Set("X-IDE-Version-Code", traexVersionCode(auth))
	req.Header.Set("X-IDE-Function", traexFunction(auth))
	if req.Header.Get("x-flow-traceparent") == "" {
		req.Header.Set("x-flow-traceparent", traexTraceparent())
	}
	var attrs map[string]string
	if auth != nil {
		attrs = auth.Attributes
	}
	util.ApplyCustomHeadersFromAttrs(req, attrs)
	return nil
}

// HttpRequest injects TRAE credentials into req and executes it.
func (e *TraexExecutor) HttpRequest(ctx context.Context, auth *cliproxyauth.Auth, req *http.Request) (*http.Response, error) {
	if req == nil {
		return nil, fmt.Errorf("traex executor: request is nil")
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

type traexPrepared struct {
	openAIBody []byte
	traexBody  []byte
	spec       registry.TraexModelSpec
}

// prepare translates the client payload to OpenAI Chat Completions, applies
// thinking config, converts it into the TRAE llm_raw_chat request document,
// and applies user payload rules once as the final semantic barrier.
func (e *TraexExecutor) prepare(ctx context.Context, auth *cliproxyauth.Auth, req cliproxyexecutor.Request, opts cliproxyexecutor.Options, baseModel string, stream bool) (*traexPrepared, error) {
	var meta map[string]any
	if auth != nil {
		meta = auth.Metadata
	}
	spec, ok := registry.LookupTraexModelFromMetadata(meta, baseModel)
	if !ok {
		return nil, statusErr{code: http.StatusBadRequest, msg: fmt.Sprintf("traex: unsupported model %q", baseModel)}
	}
	from, to := opts.SourceFormat, sdktranslator.FormatOpenAI
	originalSource := req.Payload
	if len(opts.OriginalRequest) > 0 {
		originalSource = opts.OriginalRequest
	}
	originalTranslated := helps.TranslateRequestWithCodexMultiAgentV2(ctx, opts.Headers, e.cfg, from, to, baseModel, bytes.Clone(originalSource), stream)
	body, err := helps.TranslateRequestReturningError(ctx, opts.Headers, e.cfg, from, to, baseModel, bytes.Clone(req.Payload), stream, false)
	if err != nil {
		return nil, err
	}
	openAIDoc := ojson.NewDoc(body)
	if err = openAIDoc.Set("model", baseModel); err != nil {
		return nil, fmt.Errorf("traex executor: set model: %w", err)
	}
	modelInfo := registry.LookupTraexModelInfoFromMetadata(meta, baseModel)
	if err = helps.ApplyRequestThinkingWithModelInfoDoc(openAIDoc, req, opts, from.String(), to.String(), e.Identifier(), modelInfo); err != nil {
		return nil, err
	}
	openAIBody := openAIDoc.Bytes()

	sessionID := uuid.NewString()
	fn := traexFunction(auth)
	traexDoc, err := helps.BuildTraexRequestDoc(openAIBody, spec, fn, sessionID)
	if err != nil {
		return nil, statusErr{code: http.StatusBadRequest, msg: err.Error()}
	}
	originalTraexDoc, errOriginal := helps.BuildTraexRequestDoc(originalTranslated, spec, fn, sessionID)
	var originalTraexBytes []byte
	if errOriginal == nil && originalTraexDoc != nil {
		originalTraexBytes = originalTraexDoc.Bytes()
	} else {
		originalTraexBytes = bytes.Clone(traexDoc.Bytes())
	}

	// Payload rules are the final semantic barrier and run once on the final TRAE body.
	helps.ApplyPayloadConfigWithRequestDoc(e.cfg, baseModel, traexPayloadProtocol, from.String(), "", traexDoc, originalTraexBytes,
		helps.PayloadRequestedModel(opts, req.Model), helps.PayloadRequestPath(opts), opts.Headers)
	return &traexPrepared{
		openAIBody: openAIBody,
		traexBody:  traexDoc.Bytes(),
		spec:       spec,
	}, nil
}

func (e *TraexExecutor) send(ctx context.Context, auth *cliproxyauth.Auth, reporter *helps.UsageReporter, body []byte) (*http.Response, error) {
	url := traexChatURL(auth)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")
	httpReq.Header.Set("Cache-Control", "no-cache")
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
	httpClient := reporter.TrackHTTPClientRoundTripOnly(helps.NewProxyAwareHTTPClient(ctx, e.cfg, auth, 0))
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
		log.Errorf("traex executor: close response body error: %v", errClose)
	}
	helps.AppendAPIResponseChunk(ctx, e.cfg, b)
	helps.LogWithRequestID(ctx).Debugf("traex request error, status: %d, message: %s", httpResp.StatusCode, helps.SummarizeErrorBody(httpResp.Header.Get("Content-Type"), b))
	return nil, traexHTTPError(httpResp.StatusCode, b)
}

func traexHTTPError(status int, body []byte) error {
	trimmed := strings.TrimSpace(string(body))
	if status == http.StatusForbidden {
		lower := strings.ToLower(trimmed)
		if strings.Contains(lower, "errnoauth") || strings.Contains(lower, "unauthorized") || strings.Contains(lower, "expired") || strings.Contains(lower, "authenticate") {
			status = http.StatusUnauthorized
		}
	}
	if root := ojson.ParseBytes(body); root.IsObject() {
		code := root.Get("code").Int()
		msg := strings.TrimSpace(root.Get("message").String())
		detail := strings.TrimSpace(root.Get("error").String())
		if code == 1001 {
			status = http.StatusUnauthorized
		} else if code == 4050 {
			status = http.StatusTooManyRequests
		}
		if msg != "" {
			return statusErr{code: status, msg: msg}
		}
		if detail != "" {
			return statusErr{code: status, msg: detail}
		}
	}
	if trimmed == "" {
		trimmed = http.StatusText(status)
	}
	return statusErr{code: status, msg: trimmed}
}

func traexStreamError(err error) error {
	var upstream *helps.TraexUpstreamError
	if errors.As(err, &upstream) {
		return statusErr{code: upstream.Status, msg: upstream.Error()}
	}
	return statusErr{code: http.StatusBadGateway, msg: err.Error(), streamTruncated: true}
}

// Execute performs a non-streaming request by aggregating the upstream SSE stream.
func (e *TraexExecutor) Execute(ctx context.Context, auth *cliproxyauth.Auth, req cliproxyexecutor.Request, opts cliproxyexecutor.Options) (resp cliproxyexecutor.Response, err error) {
	responseFormat := cliproxyexecutor.ResponseFormatOrSource(opts)
	baseModel := thinking.ParseSuffix(req.Model).ModelName
	reporter := helps.NewExecutorUsageReporter(ctx, e, baseModel, auth)
	defer reporter.TrackFailure(ctx, &err)

	prepared, err := e.prepare(ctx, auth, req, opts, baseModel, false)
	if err != nil {
		return resp, err
	}
	reporter.SetUpstreamModel(prepared.spec.ModelName)
	reporter.SetTranslatedReasoningEffort(prepared.openAIBody, sdktranslator.FormatOpenAI.String())
	httpResp, err := e.send(ctx, auth, reporter, prepared.traexBody)
	if err != nil {
		return resp, err
	}
	defer func() {
		if errClose := httpResp.Body.Close(); errClose != nil {
			log.Errorf("traex executor: close response body error: %v", errClose)
		}
	}()

	conv := helps.NewTraexOpenAIConverter(baseModel)
	reader := helps.NewTraexSSEReader(httpResp.Body)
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
			return resp, traexStreamError(errNext)
		}
	}
	if _, errFinish := conv.Finish(); errFinish != nil {
		helps.RecordAPIResponseError(ctx, e.cfg, errFinish)
		return resp, traexStreamError(errFinish)
	}
	data := conv.Message()
	helps.AppendAPIResponseChunk(ctx, e.cfg, data)

	var param any
	out := sdktranslator.TranslateNonStream(ctx, sdktranslator.FormatOpenAI, responseFormat, req.Model, helps.ApplyPatchOriginalRequest(req, opts), prepared.openAIBody, data, &param)
	if helps.ApplyPatchTranslationError(param) != nil || len(out) == 0 {
		return cliproxyexecutor.Response{}, statusErr{code: http.StatusBadGateway, msg: helps.ApplyPatchUpstreamErrorMessage}
	}
	reporter.Publish(ctx, helps.ParseOpenAIUsage(data))
	if responseFormat == sdktranslator.FormatOpenAIResponse {
		out = helps.EnsureResponsesUsageDetails(out)
	}
	return cliproxyexecutor.Response{Payload: out, Headers: httpResp.Header.Clone()}, nil
}

// ExecuteStream performs a streaming request against TRAE llm_raw_chat.
func (e *TraexExecutor) ExecuteStream(ctx context.Context, auth *cliproxyauth.Auth, req cliproxyexecutor.Request, opts cliproxyexecutor.Options) (_ *cliproxyexecutor.StreamResult, err error) {
	responseFormat := cliproxyexecutor.ResponseFormatOrSource(opts)
	from, to := opts.SourceFormat, sdktranslator.FormatOpenAI
	baseModel := thinking.ParseSuffix(req.Model).ModelName
	reporter := helps.NewExecutorUsageReporter(ctx, e, baseModel, auth)
	defer reporter.TrackFailure(ctx, &err)

	prepared, err := e.prepare(ctx, auth, req, opts, baseModel, true)
	if err != nil {
		return nil, err
	}
	reporter.SetUpstreamModel(prepared.spec.ModelName)
	reporter.SetTranslatedReasoningEffort(prepared.openAIBody, to.String())
	httpResp, err := e.send(ctx, auth, reporter, prepared.traexBody)
	if err != nil {
		return nil, err
	}

	originalPayload := req.Payload
	if len(opts.OriginalRequest) > 0 {
		originalPayload = opts.OriginalRequest
	}

	out := make(chan cliproxyexecutor.StreamChunk)
	go func() {
		defer close(out)
		defer func() {
			if errClose := httpResp.Body.Close(); errClose != nil {
				log.Errorf("traex executor: close response body error: %v", errClose)
			}
		}()
		var streamUsage helps.StreamUsageBuffer
		defer streamUsage.Publish(ctx, reporter)
		var param any
		origReq := helps.ApplyPatchOriginalRequest(req, opts)
		claudeInputTokens := helps.NewClaudeInputTokenState(from, to, responseFormat, originalPayload)
		helps.InitializeApplyPatchStream(ctx, to, responseFormat, req.Model, origReq, prepared.openAIBody, &param)
		applyPatchErr := statusErr{code: http.StatusBadGateway, msg: helps.ApplyPatchUpstreamErrorMessage}

		publishFailure := func(failure error) {
			helps.RecordAPIResponseError(ctx, e.cfg, failure)
			if !streamUsage.PublishFailure(ctx, reporter, failure) {
				reporter.PublishFailure(ctx, failure)
			}
			select {
			case out <- cliproxyexecutor.StreamChunk{Err: failure}:
			case <-ctx.Done():
			}
		}

		emit := func(payloads [][]byte) bool {
			for _, payload := range payloads {
				if len(payload) == 0 {
					continue
				}
				isDone := bytes.Equal(payload, []byte("[DONE]"))
				streamLine := append([]byte("data: "), payload...)
				helps.AppendAPIResponseChunk(ctx, e.cfg, streamLine)
				if !isDone {
					streamUsage.ObserveOpenAIStream(payload)
					helps.ObserveChatTokenEvent(reporter, payload)
				}
				chunks := helps.TranslateStreamWithClaudeInputTokens(ctx, to, responseFormat, req.Model, origReq, prepared.openAIBody, streamLine, &param, claudeInputTokens)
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
			return true
		}

		conv := helps.NewTraexOpenAIConverter(baseModel)
		reader := helps.NewTraexSSEReader(httpResp.Body)
		for {
			ev, errNext := reader.Next()
			if errors.Is(errNext, io.EOF) {
				break
			}
			var payloads [][]byte
			if errNext == nil {
				payloads, errNext = conv.Handle(ev)
			}
			if errNext != nil {
				publishFailure(traexStreamError(errNext))
				return
			}
			if !emit(payloads) {
				return
			}
		}
		if ctx.Err() != nil {
			return
		}
		tail, errFinish := conv.Finish()
		if errFinish != nil {
			publishFailure(traexStreamError(errFinish))
			return
		}
		if !emit(tail) {
			return
		}
		helps.EndApplyPatchStream(ctx, param, reporter, out, applyPatchErr)
	}()

	return &cliproxyexecutor.StreamResult{Headers: httpResp.Header.Clone(), Chunks: out}, nil
}

// CountTokens returns a local estimate because TRAE exposes no token-count endpoint.
func (e *TraexExecutor) CountTokens(ctx context.Context, _ *cliproxyauth.Auth, req cliproxyexecutor.Request, opts cliproxyexecutor.Options) (cliproxyexecutor.Response, error) {
	baseModel := thinking.ParseSuffix(req.Model).ModelName
	body, err := helps.TranslateRequestReturningError(ctx, opts.Headers, e.cfg, opts.SourceFormat, sdktranslator.FormatOpenAI, baseModel, bytes.Clone(req.Payload), false, false)
	if err != nil {
		return cliproxyexecutor.Response{}, err
	}
	count := int64(len(body)/4) + 1
	responseFormat := cliproxyexecutor.ResponseFormatOrSource(opts)
	out := sdktranslator.TranslateTokenCount(ctx, sdktranslator.FormatOpenAI, responseFormat, count, []byte(fmt.Sprintf(`{"total_tokens":%d}`, count)))
	return cliproxyexecutor.Response{Payload: out}, nil
}

// Refresh renews a TRAE credential via Codebase Git SSH authentication, falling
// back to reloading source_auth_path (~/.trae/cli/auth.json) if it contains a newer token.
func (e *TraexExecutor) Refresh(ctx context.Context, auth *cliproxyauth.Auth) (*cliproxyauth.Auth, error) {
	if refreshed, handled, err := helps.RefreshAuthViaHome(ctx, e.cfg, auth); handled {
		return refreshed, err
	}
	if auth == nil {
		return nil, fmt.Errorf("traex executor: auth is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	loginMethod := strings.ToLower(traexMetaString(auth, traexauth.KeyLoginMethod, "loginMethod"))
	credKind := traexauth.NormalizeCredentialKind(traexMetaString(auth, traexauth.KeyCredentialKind, "credentialKind"))
	sourcePath := traexMetaString(auth, traexauth.KeySourceAuthPath)
	currentToken := traexMetaString(auth, traexauth.KeyAccessToken, "accessToken")

	var renewed *traexauth.ImportedAccount
	var errAuth error

	if loginMethod == "" || loginMethod == traexauth.DefaultLoginMethod || credKind == traexauth.DefaultCredentialKind {
		authCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		renewed, errAuth = traexCodebaseAuthFunc(authCtx)
		cancel()
	}

	// Fallback: re-read the local TRAE CLI auth.json if SSH refresh was unavailable.
	if renewed == nil && sourcePath != "" {
		if data, errRead := os.ReadFile(sourcePath); errRead == nil {
			if accs, errParse := traexauth.ParseImportJSON(data); errParse == nil && len(accs) > 0 {
				currentUserID := traexMetaString(auth, traexauth.KeyUserID, "userId")
				if candidate, ok := selectTraexFallbackAccount(accs, currentUserID); ok &&
					candidate.AccessToken != "" && candidate.AccessToken != currentToken {
					renewed = &candidate
				}
			}
		}
	}

	if renewed == nil {
		if errAuth != nil {
			return nil, statusErr{code: http.StatusUnauthorized, msg: errAuth.Error()}
		}
		return auth, nil
	}

	if auth.Metadata == nil {
		auth.Metadata = make(map[string]any)
	}
	prevUserID := traexMetaString(auth, traexauth.KeyUserID, "userId")
	prevEmail := traexMetaString(auth, traexauth.KeyEmail)
	auth.Metadata[traexauth.KeyAccessToken] = renewed.AccessToken
	if renewed.UserID != "" {
		auth.Metadata[traexauth.KeyUserID] = renewed.UserID
		if prevEmail == "" || strings.EqualFold(prevEmail, prevUserID) {
			auth.Metadata[traexauth.KeyEmail] = renewed.UserID
		}
	}
	if renewed.ExpiresAt != "" {
		auth.Metadata[traexauth.KeyExpired] = renewed.ExpiresAt
	}
	if renewed.CredentialKind != "" {
		auth.Metadata[traexauth.KeyCredentialKind] = renewed.CredentialKind
	}
	auth.Metadata["last_refresh"] = time.Now().UTC().Format(time.RFC3339)

	// Best-effort live model catalog sync during credential refresh.
	fetchCtx, cancelFetch := context.WithTimeout(ctx, 20*time.Second)
	client := helps.NewProxyAwareHTTPClient(fetchCtx, e.cfg, auth, 20*time.Second)
	acc := traexauth.ImportedAccount{
		AccessToken:    renewed.AccessToken,
		Region:         traexMetaString(auth, traexauth.KeyRegion),
		CredentialKind: traexMetaString(auth, traexauth.KeyCredentialKind),
		BaseURL:        traexBaseURLOverride(auth),
		AppID:          traexAppID(auth),
		VersionCode:    traexVersionCode(auth),
		Function:       traexFunction(auth),
	}
	if models, errModels := traexauth.FetchModels(fetchCtx, client, acc); errModels == nil && len(models) > 0 {
		auth.Metadata[traexauth.KeyModels] = models
	}
	cancelFetch()

	return auth, nil
}

func selectTraexFallbackAccount(accs []traexauth.ImportedAccount, expectedUserID string) (traexauth.ImportedAccount, bool) {
	if len(accs) == 0 {
		return traexauth.ImportedAccount{}, false
	}
	if target := strings.TrimSpace(expectedUserID); target != "" {
		for _, acc := range accs {
			if strings.EqualFold(strings.TrimSpace(acc.UserID), target) {
				return acc, true
			}
		}
	}
	return accs[0], true
}

func traexBaseURLOverride(auth *cliproxyauth.Auth) string {
	if auth != nil && auth.Attributes != nil {
		if v := strings.TrimSpace(auth.Attributes["base_url"]); v != "" {
			return v
		}
	}
	return traexMetaString(auth, traexauth.KeyBaseURL, "baseUrl")
}

func traexChatURL(auth *cliproxyauth.Auth) string {
	region := traexMetaString(auth, traexauth.KeyRegion)
	return traexauth.ChatURL(traexauth.BaseURL(region, traexBaseURLOverride(auth)))
}

func traexAppID(auth *cliproxyauth.Auth) string {
	if v := traexMetaString(auth, traexauth.KeyAppID, "appId"); v != "" {
		return v
	}
	return traexauth.DefaultAppID
}

func traexVersionCode(auth *cliproxyauth.Auth) string {
	if v := traexMetaString(auth, traexauth.KeyVersionCode, "versionCode"); v != "" {
		return v
	}
	return traexauth.DefaultVersionCode
}

func traexFunction(auth *cliproxyauth.Auth) string {
	if v := traexMetaString(auth, traexauth.KeyFunction); v != "" {
		return v
	}
	return traexauth.DefaultFunction
}

func traexMetaString(auth *cliproxyauth.Auth, keys ...string) string {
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

func traexTraceparent() string {
	var buf [24]byte
	if _, err := rand.Read(buf[:]); err != nil {
		id := strings.ReplaceAll(uuid.NewString(), "-", "")
		return "00-" + id + "-" + id[:16] + "-01"
	}
	return "00-" + hex.EncodeToString(buf[:16]) + "-" + hex.EncodeToString(buf[16:24]) + "-01"
}
