package auth

import (
	"context"
	"fmt"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// kiroRefreshLead refreshes Kiro access tokens (valid for one hour) early.
var kiroRefreshLead = 10 * time.Minute

// KiroAuthenticator provides refresh scheduling for Kiro credentials.
// Kiro accounts are imported from exported JSON (see -kiro-import) instead of
// an interactive login.
type KiroAuthenticator struct{}

// NewKiroAuthenticator constructs a Kiro authenticator.
func NewKiroAuthenticator() *KiroAuthenticator { return &KiroAuthenticator{} }

// Provider returns the provider key.
func (a *KiroAuthenticator) Provider() string { return "kiro" }

// RefreshLead returns how long before expiry the token should be refreshed.
func (a *KiroAuthenticator) RefreshLead() *time.Duration { return &kiroRefreshLead }

// Login is not supported; use the -kiro-import command instead.
func (a *KiroAuthenticator) Login(context.Context, *config.Config, *LoginOptions) (*coreauth.Auth, error) {
	return nil, fmt.Errorf("kiro: interactive login is not supported, import an account JSON with -kiro-import")
}
