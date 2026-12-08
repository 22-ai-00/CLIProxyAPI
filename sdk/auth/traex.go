package auth

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	traexauth "github.com/router-for-me/CLIProxyAPI/v8/internal/auth/traex"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/util"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// traexRefreshLead refreshes TRAE CLI JWTs (valid ~14 days) 24 hours ahead of expiry.
var traexRefreshLead = 24 * time.Hour

// TraexAuthenticator handles Codebase Git SSH login and refresh scheduling for
// TRAE CLI (traex) credentials.
type TraexAuthenticator struct{}

// NewTraexAuthenticator constructs a TraexAuthenticator.
func NewTraexAuthenticator() *TraexAuthenticator { return &TraexAuthenticator{} }

// Provider returns the provider key.
func (a *TraexAuthenticator) Provider() string { return traexauth.ProviderKey }

// RefreshLead returns how long before expiry the token should be refreshed.
func (a *TraexAuthenticator) RefreshLead() *time.Duration { return &traexRefreshLead }

// Login authenticates via Codebase Git SSH (git@code.byted.org:builtin/cli-authenticate.git),
// verifies the resulting Cloud-CLI-JWT against /api/ide/v1/get_detail_param, and
// returns a persistable auth record.
func (a *TraexAuthenticator) Login(ctx context.Context, cfg *config.Config, opts *LoginOptions) (*coreauth.Auth, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if cfg == nil {
		cfg = &config.Config{}
	}
	authCtx, cancelAuth := context.WithTimeout(ctx, 30*time.Second)
	acc, err := traexauth.AuthenticateViaCodebaseGit(authCtx)
	cancelAuth()
	if err != nil {
		return nil, err
	}
	if opts != nil && opts.Metadata != nil {
		if region := strings.TrimSpace(opts.Metadata["region"]); region != "" {
			acc.Region = traexauth.NormalizeRegion(region)
		}
		if baseURL := strings.TrimSpace(opts.Metadata["base_url"]); baseURL != "" {
			acc.BaseURL = baseURL
		}
	}

	fetchCtx, cancelFetch := context.WithTimeout(ctx, 30*time.Second)
	client := util.SetProxy(&cfg.SDKConfig, &http.Client{Timeout: 30 * time.Second})
	models, errFetch := traexauth.FetchModels(fetchCtx, client, *acc)
	cancelFetch()
	if errFetch != nil {
		return nil, fmt.Errorf("traex login verification failed: %w", errFetch)
	}
	acc.Models = models

	id := acc.UserID
	if id == "" {
		id = "default"
	}
	fileName := fmt.Sprintf("traex-%s.json", sanitizeTraexFilePart(id))
	meta := acc.Metadata()
	meta["last_refresh"] = time.Now().UTC().Format(time.RFC3339)
	meta["label"] = id

	return &coreauth.Auth{
		ID:       fileName,
		Provider: traexauth.ProviderKey,
		FileName: fileName,
		Label:    id,
		Metadata: meta,
	}, nil
}

func sanitizeTraexFilePart(s string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), "._-")
	if out == "" {
		return "account"
	}
	return out
}
