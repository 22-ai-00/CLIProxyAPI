// Package traex implements credential handling, Codebase Git SSH authentication,
// and remote model catalog discovery for TRAE CLI (traex) accounts.
package traex

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/MoeForge/moego/base64"
	"github.com/MoeForge/moego/ojson"
	log "github.com/sirupsen/logrus"
)

const (
	// ProviderKey is the provider identifier used in auth files and executors.
	ProviderKey = "traex"

	// DefaultRegion is the default TRAE deployment region.
	DefaultRegion = "CN"

	// DefaultAppID is the X-App-Id sent by TRAE CLI to the copilot gateway.
	DefaultAppID = "6eefa01c-1036-4c7e-9ca5-d891f63bfcd8"

	// DefaultVersionCode is the X-IDE-Version-Code sent by TRAE CLI.
	DefaultVersionCode = "1741255278"

	// DefaultFunction is the surface function sent by TRAE CLI.
	DefaultFunction = "traecli_next"

	// DefaultCredentialKind is the credential kind produced by Codebase Git auth.
	DefaultCredentialKind = "cloud_cli_jwt"

	// DefaultLoginMethod is the login method for Codebase Git SSH auth.
	DefaultLoginMethod = "git_codebase"

	// CodebaseAuthRepo is the Git SSH endpoint that issues X-Code-JWT credentials.
	CodebaseAuthRepo = "git@code.byted.org:builtin/cli-authenticate.git"

	// DefaultCNBaseURL is the CN employee TRAE gateway base URL.
	DefaultCNBaseURL = "https://copilot-cn.bytedance.net"

	// DefaultSGBaseURL is the SG / I18N TRAE gateway base URL.
	DefaultSGBaseURL = "https://copilot-sg.byteintl.net"

	// DefaultUSBaseURL is the US TRAE gateway base URL.
	DefaultUSBaseURL = "https://copilot.byteintl.net"

	// ChatEndpointPath is the streaming raw chat API path.
	ChatEndpointPath = "/api/ide/v2/llm_raw_chat"

	// ModelsEndpointPath is the model detail catalog API path.
	ModelsEndpointPath = "/api/ide/v1/get_detail_param"
)

// Metadata keys stored in traex auth files.
const (
	KeyAccessToken    = "access_token"
	KeyUserID         = "user_id"
	KeyEmail          = "email"
	KeyRegion         = "region"
	KeyCredentialKind = "credential_kind"
	KeyLoginMethod    = "login_method"
	KeyExpired        = "expired"
	KeyBaseURL        = "base_url"
	KeyAppID          = "app_id"
	KeyVersionCode    = "version_code"
	KeyFunction       = "function"
	KeySourceAuthPath = "source_auth_path"
	KeyModels         = "traex_models"
)

// HTTPStatusError reports a non-2xx HTTP response from a TRAE gateway endpoint.
type HTTPStatusError struct {
	Status int
	Body   string
}

func (e *HTTPStatusError) Error() string {
	return fmt.Sprintf("traex request failed: status %d: %s", e.Status, e.Body)
}

// StatusCode returns the HTTP status code of the error.
func (e *HTTPStatusError) StatusCode() int { return e.Status }

// JWTClaims holds the subset of JWT payload claims used for TRAE auth records.
type JWTClaims struct {
	Subject   string
	Issuer    string
	Audience  string
	IssuedAt  time.Time
	ExpiresAt time.Time
}

// RemoteModelEntry describes one model variant returned by /api/ide/v1/get_detail_param.
type RemoteModelEntry struct {
	ID              string   `json:"id"`
	ConfigName      string   `json:"config_name"`
	ModelName       string   `json:"model_name"`
	DisplayName     string   `json:"display_name"`
	OwnedBy         string   `json:"owned_by"`
	ContextLength   int      `json:"context_length"`
	MaxOutputTokens int      `json:"max_output_tokens"`
	Levels          []string `json:"levels,omitempty"`
	Images          bool     `json:"images"`
}

// ImportedAccount is a normalized TRAE CLI account ready to persist into the auth store.
type ImportedAccount struct {
	AccessToken    string
	UserID         string
	Region         string
	CredentialKind string
	LoginMethod    string
	ExpiresAt      string
	BaseURL        string
	AppID          string
	VersionCode    string
	Function       string
	SourceAuthPath string
	Models         []RemoteModelEntry
}

// NormalizeRegion normalizes a TRAE deployment region, defaulting to CN.
func NormalizeRegion(region string) string {
	switch strings.ToUpper(strings.TrimSpace(region)) {
	case "", "CN":
		return "CN"
	case "SG", "I18N":
		return "SG"
	case "US", "TTP":
		return "US"
	default:
		return strings.ToUpper(strings.TrimSpace(region))
	}
}

// NormalizeCredentialKind returns a normalized credential_kind value.
func NormalizeCredentialKind(kind string) string {
	k := strings.ToLower(strings.TrimSpace(kind))
	if k == "" {
		return DefaultCredentialKind
	}
	return k
}

// BaseURL resolves the TRAE gateway base URL for region or an explicit override.
func BaseURL(region, override string) string {
	if trimmed := strings.TrimRight(strings.TrimSpace(override), "/"); trimmed != "" {
		return trimmed
	}
	switch NormalizeRegion(region) {
	case "SG":
		return DefaultSGBaseURL
	case "US":
		return DefaultUSBaseURL
	default:
		return DefaultCNBaseURL
	}
}

// ChatURL returns the full llm_raw_chat URL for the resolved base URL.
func ChatURL(baseURL string) string {
	return strings.TrimRight(strings.TrimSpace(baseURL), "/") + ChatEndpointPath
}

// ModelsURL returns the full get_detail_param URL for the resolved base URL.
func ModelsURL(baseURL string) string {
	return strings.TrimRight(strings.TrimSpace(baseURL), "/") + ModelsEndpointPath
}

// AuthorizationHeaderValue formats the Authorization header for a TRAE credential kind.
func AuthorizationHeaderValue(credentialKind, accessToken string) string {
	token := strings.TrimSpace(accessToken)
	if token == "" {
		return ""
	}
	switch NormalizeCredentialKind(credentialKind) {
	case "cloud_cli_jwt":
		return "Cloud-CLI-JWT " + token
	case "cloud_ide_jwt":
		return "Cloud-IDE-JWT " + token
	case "codebase_user_jwt":
		return "Codebase-User-JWT " + token
	case "proxy_bearer", "trae_oauth":
		return "Bearer " + token
	default:
		return "Cloud-CLI-JWT " + token
	}
}

// DefaultCLIAuthPath returns the default local TRAE CLI auth.json path (~/.trae/cli/auth.json).
func DefaultCLIAuthPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("traex: resolve home directory: %w", err)
	}
	return filepath.Join(home, ".trae", "cli", "auth.json"), nil
}

// ExpandPath resolves "~", "default", and "auto" to the local TRAE CLI auth.json path.
func ExpandPath(path string) (string, error) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" || strings.EqualFold(trimmed, "default") || strings.EqualFold(trimmed, "auto") {
		return DefaultCLIAuthPath()
	}
	if trimmed == "~" || strings.HasPrefix(trimmed, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("traex: resolve home directory: %w", err)
		}
		if trimmed == "~" {
			return home, nil
		}
		return filepath.Join(home, trimmed[2:]), nil
	}
	return trimmed, nil
}

// ParseJWTClaims decodes a JWT payload without verifying its signature.
func ParseJWTClaims(token string) (*JWTClaims, error) {
	parts := strings.Split(strings.TrimSpace(token), ".")
	if len(parts) != 3 {
		return nil, fmt.Errorf("traex: invalid JWT format (expected 3 segments, got %d)", len(parts))
	}
	payloadBytes, err := decodeBase64URL(parts[1])
	if err != nil {
		return nil, fmt.Errorf("traex: decode JWT payload: %w", err)
	}
	root := ojson.ParseBytes(payloadBytes)
	if !root.IsObject() {
		return nil, fmt.Errorf("traex: JWT payload is not a JSON object")
	}
	claims := &JWTClaims{
		Subject:  strings.TrimSpace(root.Get("sub").String()),
		Issuer:   strings.TrimSpace(root.Get("iss").String()),
		Audience: strings.TrimSpace(root.Get("aud").String()),
	}
	if iat := root.Get("iat").Int(); iat > 0 {
		claims.IssuedAt = time.Unix(iat, 0).UTC()
	}
	if exp := root.Get("exp").Int(); exp > 0 {
		claims.ExpiresAt = time.Unix(exp, 0).UTC()
	}
	return claims, nil
}

func decodeBase64URL(segment string) ([]byte, error) {
	if decoded, err := base64.RawURLEncoding.DecodeString(segment); err == nil {
		return decoded, nil
	}
	padded := segment
	switch len(padded) % 4 {
	case 2:
		padded += "=="
	case 3:
		padded += "="
	}
	return base64.URLEncoding.DecodeString(padded)
}

// ParseImportJSON parses a TRAE CLI auth.json file (nested {"trae": {...}}),
// a single flat account JSON object, or a JSON array of account objects.
func ParseImportJSON(data []byte) ([]ImportedAccount, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("traex: empty auth JSON")
	}
	root := ojson.ParseBytes(trimmed)
	var raws []ojson.Result
	switch {
	case root.IsArray():
		raws = root.Array()
	case root.IsObject():
		raws = []ojson.Result{root}
	default:
		return nil, fmt.Errorf("traex: auth JSON must be an object or array")
	}

	accounts := make([]ImportedAccount, 0, len(raws))
	for i, item := range raws {
		if !item.IsObject() {
			return nil, fmt.Errorf("traex account #%d: entry is not a JSON object", i+1)
		}
		src := item
		if nested := item.Get("trae"); nested.IsObject() {
			src = nested
		}
		acc := ImportedAccount{
			AccessToken:    pickResult(src, "access_token", "accessToken", "token"),
			UserID:         pickResult(src, "user_id", "userId", "sub", "email"),
			Region:         NormalizeRegion(pickResult(src, "region")),
			CredentialKind: NormalizeCredentialKind(pickResult(src, "credential_kind", "credentialKind")),
			LoginMethod:    pickResult(src, "login_method", "loginMethod"),
			ExpiresAt:      pickResult(src, "expires_at", "expiresAt", "expired"),
			BaseURL:        pickResult(src, "base_url", "baseUrl"),
			AppID:          pickResult(src, "app_id", "appId"),
			VersionCode:    pickResult(src, "version_code", "versionCode"),
			Function:       pickResult(src, "function"),
		}
		if acc.AccessToken == "" {
			return nil, fmt.Errorf("traex account #%d: access_token is required", i+1)
		}
		if claims, errClaims := ParseJWTClaims(acc.AccessToken); errClaims == nil {
			if acc.UserID == "" && claims.Subject != "" {
				acc.UserID = claims.Subject
			}
			if acc.ExpiresAt == "" && !claims.ExpiresAt.IsZero() {
				acc.ExpiresAt = claims.ExpiresAt.Format(time.RFC3339)
			}
		}
		if acc.LoginMethod == "" {
			acc.LoginMethod = DefaultLoginMethod
		}
		accounts = append(accounts, acc)
	}
	if len(accounts) == 0 {
		return nil, fmt.Errorf("traex: no accounts found in auth JSON")
	}
	return accounts, nil
}

// ParseCodebaseAuthOutput extracts the X-Code-JWT token from git ls-remote output.
func ParseCodebaseAuthOutput(output string) (*ImportedAccount, error) {
	token := ""
	for _, line := range strings.Split(output, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "X-Code-JWT ") {
			token = strings.TrimSpace(strings.TrimPrefix(trimmed, "X-Code-JWT "))
			break
		}
		if strings.HasPrefix(trimmed, "X-Code-JWT:") {
			token = strings.TrimSpace(strings.TrimPrefix(trimmed, "X-Code-JWT:"))
			break
		}
	}
	if token == "" {
		return nil, fmt.Errorf("traex codebase auth: git output did not include X-Code-JWT")
	}
	claims, err := ParseJWTClaims(token)
	if err != nil {
		return nil, fmt.Errorf("traex codebase auth: %w", err)
	}
	if claims.Subject == "" {
		return nil, fmt.Errorf("traex codebase auth: X-Code-JWT payload did not include sub")
	}
	acc := &ImportedAccount{
		AccessToken:    token,
		UserID:         claims.Subject,
		Region:         DefaultRegion,
		CredentialKind: DefaultCredentialKind,
		LoginMethod:    DefaultLoginMethod,
	}
	if !claims.ExpiresAt.IsZero() {
		acc.ExpiresAt = claims.ExpiresAt.Format(time.RFC3339)
	}
	return acc, nil
}

// AuthenticateViaCodebaseGit obtains a fresh Cloud-CLI-JWT credential through
// Codebase Git SSH authentication, matching TRAE CLI's git_codebase login flow.
func AuthenticateViaCodebaseGit(ctx context.Context) (*ImportedAccount, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	sshCommands := []string{
		"ssh -o BatchMode=yes -o StrictHostKeyChecking=accept-new",
		"ssh -o BatchMode=yes -o StrictHostKeyChecking=no",
	}
	var lastOut string
	var lastErr error
	for _, sshCmd := range sshCommands {
		cmd := exec.CommandContext(ctx, "git", "ls-remote", CodebaseAuthRepo)
		cmd.Env = append(os.Environ(), "GIT_SSH_COMMAND="+sshCmd, "GIT_TERMINAL_PROMPT=0")
		outBytes, errRun := cmd.CombinedOutput()
		outStr := string(outBytes)
		if acc, errParse := ParseCodebaseAuthOutput(outStr); errParse == nil {
			return acc, nil
		}
		lastOut = outStr
		lastErr = errRun
		if !isUnsupportedSSHAcceptNewError(outStr) {
			break
		}
	}
	if lastErr != nil && !errors.Is(ctx.Err(), context.Canceled) && !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil, fmt.Errorf("traex codebase auth failed (%v): %s", lastErr, summarizeAuthOutput(lastOut))
	}
	if ctx.Err() != nil {
		return nil, fmt.Errorf("traex codebase auth: %w", ctx.Err())
	}
	return nil, fmt.Errorf("traex codebase auth failed: %s", summarizeAuthOutput(lastOut))
}

func isUnsupportedSSHAcceptNewError(out string) bool {
	lower := strings.ToLower(out)
	return strings.Contains(lower, "accept-new") &&
		(strings.Contains(lower, "unsupported option") || strings.Contains(lower, "bad configuration option"))
}

func summarizeAuthOutput(out string) string {
	var lines []string
	for _, line := range strings.Split(out, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "X-Code-JWT") {
			continue
		}
		lines = append(lines, trimmed)
		if len(lines) >= 4 {
			break
		}
	}
	if len(lines) == 0 {
		return "no details returned by git ls-remote"
	}
	return strings.Join(lines, " | ")
}

// FetchModels queries /api/ide/v1/get_detail_param to verify credentials and
// retrieve the live model catalog available to the account.
func FetchModels(ctx context.Context, client *http.Client, acc ImportedAccount) ([]RemoteModelEntry, error) {
	if strings.TrimSpace(acc.AccessToken) == "" {
		return nil, fmt.Errorf("traex fetch models: access_token is empty")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	fn := strings.TrimSpace(acc.Function)
	if fn == "" {
		fn = DefaultFunction
	}
	appID := strings.TrimSpace(acc.AppID)
	if appID == "" {
		appID = DefaultAppID
	}
	versionCode := strings.TrimSpace(acc.VersionCode)
	if versionCode == "" {
		versionCode = DefaultVersionCode
	}

	reqDoc := ojson.NewDocString(`{}`)
	if err := reqDoc.Set("function", fn); err != nil {
		return nil, err
	}
	url := ModelsURL(BaseURL(acc.Region, acc.BaseURL))
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(reqDoc.Bytes()))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", AuthorizationHeaderValue(acc.CredentialKind, acc.AccessToken))
	httpReq.Header.Set("X-App-Id", appID)
	httpReq.Header.Set("X-IDE-Version-Code", versionCode)

	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("traex fetch models: %w", err)
	}
	defer func() {
		if errClose := resp.Body.Close(); errClose != nil {
			log.Errorf("traex fetch models: close body error: %v", errClose)
		}
	}()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, fmt.Errorf("traex fetch models: read body: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &HTTPStatusError{Status: resp.StatusCode, Body: strings.TrimSpace(string(body))}
	}
	return ParseDetailParamResponse(body)
}

// ParseDetailParamResponse converts a /api/ide/v1/get_detail_param JSON body
// into normalized client-facing model entries (standard and -max variants).
func ParseDetailParamResponse(data []byte) ([]RemoteModelEntry, error) {
	root := ojson.ParseBytes(data)
	if !root.IsObject() {
		return nil, fmt.Errorf("traex get_detail_param: response is not a JSON object")
	}
	list := root.Get("config_info_list")
	if !list.Exists() || !list.IsArray() {
		return nil, fmt.Errorf("traex get_detail_param: missing config_info_list")
	}

	entries := make([]RemoteModelEntry, 0, len(list.Array())*2)
	seen := make(map[string]struct{})
	for _, cfg := range list.Array() {
		if cfg.Get("config_switch").Exists() && !cfg.Get("config_switch").Bool() {
			continue
		}
		if cfg.Get("is_invisible_to_user").Bool() {
			continue
		}
		configName := strings.TrimSpace(cfg.Get("config_name").String())
		if configName == "" {
			continue
		}
		displayCfg := cfg.Get("display_config")
		displayName := strings.TrimSpace(displayCfg.Get("display_name").String())
		if displayName == "" {
			displayName = configName
		}
		baseID := strings.ToLower(displayName)
		ownedBy := inferOwnedBy(configName, displayName)
		images := displayCfg.Get("multimodal").Bool()
		isReasoning := strings.EqualFold(strings.TrimSpace(displayCfg.Get("model_capability").String()), "reasoning_model")
		levels := inferReasoningLevels(configName, displayName, isReasoning)

		ctxDev := int(cfg.Get("context_window_tokens.dev").Int())
		ctxMax := int(cfg.Get("context_window_tokens.max").Int())

		var devDetail, maxDetail ojson.Result
		for _, md := range cfg.Get("model_detail_list").Array() {
			mn := strings.TrimSpace(md.Get("model_name").String())
			switch {
			case strings.HasSuffix(mn, "__max"):
				if !maxDetail.Exists() {
					maxDetail = md
				}
			case strings.HasSuffix(mn, "__dev"):
				if !devDetail.Exists() {
					devDetail = md
				}
			default:
				if !devDetail.Exists() {
					devDetail = md
				}
			}
		}

		// Standard (__dev) entry.
		if devDetail.Exists() {
			modelName := strings.TrimSpace(devDetail.Get("model_name").String())
			if modelName == "" {
				modelName = configName + "__dev"
			}
			ctxLen := ctxDev
			if ctxLen <= 0 {
				ctxLen = int(devDetail.Get("prompt_max_tokens").Int() + devDetail.Get("max_tokens").Int())
			}
			maxOut := int(devDetail.Get("max_tokens").Int())
			if _, dup := seen[baseID]; !dup {
				seen[baseID] = struct{}{}
				entries = append(entries, RemoteModelEntry{
					ID:              baseID,
					ConfigName:      configName,
					ModelName:       modelName,
					DisplayName:     displayName,
					OwnedBy:         ownedBy,
					ContextLength:   ctxLen,
					MaxOutputTokens: maxOut,
					Levels:          levels,
					Images:          images,
				})
			}
		}

		// Extended context (__max) entry when available.
		if maxDetail.Exists() {
			modelName := strings.TrimSpace(maxDetail.Get("model_name").String())
			if modelName == "" {
				modelName = configName + "__max"
			}
			maxID := baseID + "-max"
			ctxLen := ctxMax
			if ctxLen <= 0 {
				ctxLen = int(maxDetail.Get("prompt_max_tokens").Int() + maxDetail.Get("max_tokens").Int())
			}
			maxOut := int(maxDetail.Get("max_tokens").Int())
			if _, dup := seen[maxID]; !dup {
				seen[maxID] = struct{}{}
				entries = append(entries, RemoteModelEntry{
					ID:              maxID,
					ConfigName:      configName,
					ModelName:       modelName,
					DisplayName:     displayName + " Max",
					OwnedBy:         ownedBy,
					ContextLength:   ctxLen,
					MaxOutputTokens: maxOut,
					Levels:          levels,
					Images:          images,
				})
			}
		}
	}
	return entries, nil
}

func inferOwnedBy(configName, displayName string) string {
	lower := strings.ToLower(configName + " " + displayName)
	switch {
	case strings.Contains(lower, "seed"), strings.Contains(lower, "doubao"):
		return "bytedance"
	case strings.Contains(lower, "deepseek"):
		return "deepseek"
	case strings.Contains(lower, "glm"):
		return "zhipu"
	case strings.Contains(lower, "gpt"):
		return "openai"
	case strings.Contains(lower, "claude"):
		return "anthropic"
	case strings.Contains(lower, "gemini"):
		return "google"
	default:
		return "traex"
	}
}

func inferReasoningLevels(configName, displayName string, isReasoning bool) []string {
	if !isReasoning {
		return nil
	}
	lower := strings.ToLower(configName + " " + displayName)
	switch {
	case strings.Contains(lower, "gpt-"):
		return []string{"low", "medium", "high", "xhigh"}
	default:
		return []string{"low", "medium", "high", "max"}
	}
}

// Metadata returns the auth-file metadata map for the account.
func (a ImportedAccount) Metadata() map[string]any {
	meta := map[string]any{
		"type":            ProviderKey,
		"auth_kind":       "oauth",
		KeyAccessToken:    a.AccessToken,
		KeyRegion:         NormalizeRegion(a.Region),
		KeyCredentialKind: NormalizeCredentialKind(a.CredentialKind),
	}
	if a.UserID != "" {
		meta[KeyUserID] = a.UserID
		meta[KeyEmail] = a.UserID
	}
	if a.LoginMethod != "" {
		meta[KeyLoginMethod] = a.LoginMethod
	}
	if a.ExpiresAt != "" {
		meta[KeyExpired] = a.ExpiresAt
	}
	if a.BaseURL != "" {
		meta[KeyBaseURL] = a.BaseURL
	}
	if a.AppID != "" {
		meta[KeyAppID] = a.AppID
	}
	if a.VersionCode != "" {
		meta[KeyVersionCode] = a.VersionCode
	}
	if a.Function != "" {
		meta[KeyFunction] = a.Function
	}
	if a.SourceAuthPath != "" {
		meta[KeySourceAuthPath] = a.SourceAuthPath
	}
	if len(a.Models) > 0 {
		meta[KeyModels] = a.Models
	}
	return meta
}

func pickResult(obj ojson.Result, keys ...string) string {
	for _, k := range keys {
		if v := obj.Get(k); v.Exists() && v.Type == ojson.String {
			if s := strings.TrimSpace(v.String()); s != "" {
				return s
			}
		}
	}
	return ""
}
