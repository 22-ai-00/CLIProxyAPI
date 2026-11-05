// Package kiro implements credential handling for Kiro (Amazon Q Developer)
// accounts authenticated through AWS Builder ID or IAM Identity Center.
package kiro

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	// ProviderKey is the provider identifier used in auth files.
	ProviderKey = "kiro"
	// DefaultRegion is the AWS region of the Kiro service.
	DefaultRegion = "us-east-1"
)

// Metadata keys stored in kiro auth files.
const (
	KeyAccessToken  = "access_token"
	KeyRefreshToken = "refresh_token"
	KeyClientID     = "client_id"
	KeyClientSecret = "client_secret"
	KeyRegion       = "region"
	KeyAuthMethod   = "auth_method"
	KeyProfileArn   = "profile_arn"
	KeyExpired      = "expired"
	KeyEmail        = "email"
)

// TokenResult is the outcome of a token refresh.
type TokenResult struct {
	AccessToken  string
	RefreshToken string
	ExpiresAt    time.Time
}

// RefreshError reports a non-2xx response from the token endpoint.
type RefreshError struct {
	Status int
	Body   string
}

func (e *RefreshError) Error() string {
	return fmt.Sprintf("kiro token refresh failed: status %d: %s", e.Status, e.Body)
}

// StatusCode returns the HTTP status of the failed refresh.
func (e *RefreshError) StatusCode() int { return e.Status }

// OIDCTokenURL returns the AWS SSO OIDC token endpoint for region.
func OIDCTokenURL(region string) string {
	return "https://oidc." + NormalizeRegion(region) + ".amazonaws.com/token"
}

// ChatURL returns the generateAssistantResponse endpoint for region.
func ChatURL(region string) string {
	return "https://q." + NormalizeRegion(region) + ".amazonaws.com/generateAssistantResponse"
}

// ChatRegion returns the Kiro service region. The OIDC region of IAM Identity
// Center accounts may differ from the service region, so the region is taken
// from the CodeWhisperer profile ARN (arn:aws:codewhisperer:<region>:...) and
// defaults to us-east-1.
func ChatRegion(profileArn string) string {
	parts := strings.Split(strings.TrimSpace(profileArn), ":")
	if len(parts) > 3 && parts[0] == "arn" && parts[3] != "" {
		return NormalizeRegion(parts[3])
	}
	return DefaultRegion
}

// NormalizeRegion returns region or the default region when empty.
func NormalizeRegion(region string) string {
	region = strings.ToLower(strings.TrimSpace(region))
	if region == "" {
		return DefaultRegion
	}
	return region
}

// RefreshToken exchanges a refresh token through the AWS SSO OIDC endpoint.
func RefreshToken(ctx context.Context, client *http.Client, region, clientID, clientSecret, refreshToken string) (*TokenResult, error) {
	if strings.TrimSpace(refreshToken) == "" {
		return nil, fmt.Errorf("kiro token refresh: refresh token is empty")
	}
	if strings.TrimSpace(clientID) == "" || strings.TrimSpace(clientSecret) == "" {
		return nil, fmt.Errorf("kiro token refresh: client_id and client_secret are required")
	}
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	body, err := json.Marshal(map[string]string{
		"clientId":     clientID,
		"clientSecret": clientSecret,
		"refreshToken": refreshToken,
		"grantType":    "refresh_token",
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, OIDCTokenURL(region), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("kiro token refresh: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("kiro token refresh: read response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &RefreshError{Status: resp.StatusCode, Body: strings.TrimSpace(string(data))}
	}
	var parsed struct {
		AccessToken  string `json:"accessToken"`
		RefreshToken string `json:"refreshToken"`
		ExpiresIn    int64  `json:"expiresIn"`
	}
	if err = json.Unmarshal(data, &parsed); err != nil {
		return nil, fmt.Errorf("kiro token refresh: decode response: %w", err)
	}
	if parsed.AccessToken == "" {
		return nil, fmt.Errorf("kiro token refresh: response has no access token")
	}
	expiresIn := parsed.ExpiresIn
	if expiresIn <= 0 {
		expiresIn = 3600
	}
	return &TokenResult{
		AccessToken:  parsed.AccessToken,
		RefreshToken: parsed.RefreshToken,
		ExpiresAt:    time.Now().Add(time.Duration(expiresIn) * time.Second).UTC(),
	}, nil
}

// ImportedAccount is a normalized Kiro account parsed from an exported JSON.
type ImportedAccount struct {
	Email        string
	AccessToken  string
	RefreshToken string
	ClientID     string
	ClientSecret string
	Region       string
	AuthMethod   string
	ProfileArn   string
	ExpiresAt    string
}

// ParseImportJSON accepts a single account object or an array of accounts in
// the camelCase format exported by Kiro account tools, or the snake_case
// format stored by CLIProxyAPI.
func ParseImportJSON(data []byte) ([]ImportedAccount, error) {
	trimmed := bytes.TrimSpace(data)
	var raws []map[string]any
	if len(trimmed) > 0 && trimmed[0] == '[' {
		if err := json.Unmarshal(trimmed, &raws); err != nil {
			return nil, fmt.Errorf("invalid kiro account list: %w", err)
		}
	} else {
		var one map[string]any
		if err := json.Unmarshal(trimmed, &one); err != nil {
			return nil, fmt.Errorf("invalid kiro account json: %w", err)
		}
		raws = []map[string]any{one}
	}
	accounts := make([]ImportedAccount, 0, len(raws))
	for i, raw := range raws {
		acc := ImportedAccount{
			Email:        pick(raw, "email", "Email"),
			AccessToken:  pick(raw, "accessToken", "access_token"),
			RefreshToken: pick(raw, "refreshToken", "refresh_token"),
			ClientID:     pick(raw, "clientId", "client_id"),
			ClientSecret: pick(raw, "clientSecret", "client_secret"),
			Region:       NormalizeRegion(pick(raw, "region")),
			AuthMethod:   pick(raw, "provider", "authMethod", "auth_method"),
			ProfileArn:   pick(raw, "profileArn", "profile_arn"),
			ExpiresAt:    pick(raw, "expiresAt", "expired", "expires_at"),
		}
		if acc.RefreshToken == "" {
			return nil, fmt.Errorf("kiro account #%d: refreshToken is required", i+1)
		}
		if acc.ClientID == "" || acc.ClientSecret == "" {
			return nil, fmt.Errorf("kiro account #%d: clientId and clientSecret are required (only Builder ID / IAM Identity Center accounts are supported)", i+1)
		}
		accounts = append(accounts, acc)
	}
	if len(accounts) == 0 {
		return nil, fmt.Errorf("no kiro accounts found")
	}
	return accounts, nil
}

// Metadata returns the auth-file metadata for the account.
func (a ImportedAccount) Metadata() map[string]any {
	meta := map[string]any{
		"type":          ProviderKey,
		KeyAccessToken:  a.AccessToken,
		KeyRefreshToken: a.RefreshToken,
		KeyClientID:     a.ClientID,
		KeyClientSecret: a.ClientSecret,
		KeyRegion:       NormalizeRegion(a.Region),
		"auth_kind":     "oauth",
	}
	if a.Email != "" {
		meta[KeyEmail] = a.Email
	}
	if a.AuthMethod != "" {
		meta[KeyAuthMethod] = a.AuthMethod
	}
	if a.ProfileArn != "" {
		meta[KeyProfileArn] = a.ProfileArn
	}
	if a.ExpiresAt != "" {
		meta[KeyExpired] = a.ExpiresAt
	}
	return meta
}

func pick(raw map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := raw[k].(string); ok {
			if s := strings.TrimSpace(v); s != "" {
				return s
			}
		}
	}
	return ""
}
