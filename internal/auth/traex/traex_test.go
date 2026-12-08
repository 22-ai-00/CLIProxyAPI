package traex

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/MoeForge/moego/base64"
	"github.com/MoeForge/moego/ojson"
)

func makeTestJWT(t *testing.T, payloadJSON string) string {
	t.Helper()
	hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"ES256","typ":"JWT"}`))
	pay := base64.RawURLEncoding.EncodeToString([]byte(payloadJSON))
	return hdr + "." + pay + ".sig"
}

func TestParseJWTClaims(t *testing.T) {
	tok := makeTestJWT(t, `{"sub":"alice","iss":"Code","aud":"Code","iat":1700000000,"exp":1701000000}`)
	claims, err := ParseJWTClaims(tok)
	if err != nil {
		t.Fatalf("ParseJWTClaims failed: %v", err)
	}
	if claims.Subject != "alice" || claims.Issuer != "Code" || claims.Audience != "Code" {
		t.Fatalf("unexpected claims: %+v", claims)
	}
	if claims.ExpiresAt.Unix() != 1701000000 {
		t.Fatalf("exp = %d, want 1701000000", claims.ExpiresAt.Unix())
	}

	if _, errBad := ParseJWTClaims("not-a-jwt"); errBad == nil {
		t.Fatal("expected error for malformed JWT")
	}
}

func TestParseImportJSONFormats(t *testing.T) {
	tok := makeTestJWT(t, `{"sub":"bob","exp":1797358672}`)

	// 1. Native ~/.trae/cli/auth.json nested format.
	nested := `{"auth_mode":"trae","OPENAI_API_KEY":null,"trae":{"access_token":"` + tok + `","user_id":"alice","expires_at":"2026-12-15T18:17:52Z","region":"CN","version":2,"login_method":"git_codebase","credential_kind":"cloud_cli_jwt"}}`
	accs, err := ParseImportJSON([]byte(nested))
	if err != nil {
		t.Fatalf("ParseImportJSON nested failed: %v", err)
	}
	if len(accs) != 1 {
		t.Fatalf("len = %d, want 1", len(accs))
	}
	if accs[0].UserID != "alice" || accs[0].Region != "CN" || accs[0].CredentialKind != "cloud_cli_jwt" || accs[0].LoginMethod != "git_codebase" {
		t.Fatalf("unexpected nested account: %+v", accs[0])
	}

	// 2. Flat object without user_id / expires_at — backfilled from JWT claims.
	flat := `{"access_token":"` + tok + `","region":"sg"}`
	accs, err = ParseImportJSON([]byte(flat))
	if err != nil {
		t.Fatalf("ParseImportJSON flat failed: %v", err)
	}
	if accs[0].UserID != "bob" {
		t.Fatalf("UserID = %q, want bob", accs[0].UserID)
	}
	wantExp := time.Unix(1797358672, 0).UTC().Format(time.RFC3339)
	if accs[0].ExpiresAt != wantExp {
		t.Fatalf("ExpiresAt = %q, want %q", accs[0].ExpiresAt, wantExp)
	}
	if accs[0].Region != "SG" {
		t.Fatalf("Region = %q, want SG", accs[0].Region)
	}

	// 3. Array of accounts.
	arr := `[{"access_token":"` + tok + `"},{"access_token":"` + tok + `","user_id":"second"}]`
	accs, err = ParseImportJSON([]byte(arr))
	if err != nil || len(accs) != 2 || accs[1].UserID != "second" {
		t.Fatalf("ParseImportJSON array = %+v, err = %v", accs, err)
	}

	// 4. Missing access_token.
	if _, errMissing := ParseImportJSON([]byte(`{"trae":{"user_id":"x"}}`)); errMissing == nil {
		t.Fatal("expected error when access_token is missing")
	}
}

func TestParseCodebaseAuthOutput(t *testing.T) {
	tok := makeTestJWT(t, `{"sub":"devuser","iss":"Code","exp":1797358672}`)
	raw := "X-Code-API-Endpoint https://code.byted.org/api/v2/\nX-Code-JWT " + tok + "\nfatal: Could not read from remote repository.\n"
	acc, err := ParseCodebaseAuthOutput(raw)
	if err != nil {
		t.Fatalf("ParseCodebaseAuthOutput failed: %v", err)
	}
	if acc.UserID != "devuser" || acc.AccessToken != tok || acc.CredentialKind != DefaultCredentialKind || acc.LoginMethod != DefaultLoginMethod {
		t.Fatalf("unexpected account: %+v", acc)
	}

	if _, errNoJWT := ParseCodebaseAuthOutput("fatal: Permission denied (publickey)."); errNoJWT == nil {
		t.Fatal("expected error when X-Code-JWT is absent")
	}
	noSubTok := makeTestJWT(t, `{"iss":"Code"}`)
	if _, errNoSub := ParseCodebaseAuthOutput("X-Code-JWT " + noSubTok); errNoSub == nil {
		t.Fatal("expected error when sub claim is absent")
	}
}

func TestAuthorizationHeaderValueAndURLs(t *testing.T) {
	cases := []struct {
		kind string
		want string
	}{
		{"", "Cloud-CLI-JWT tok"},
		{"cloud_cli_jwt", "Cloud-CLI-JWT tok"},
		{"cloud_ide_jwt", "Cloud-IDE-JWT tok"},
		{"codebase_user_jwt", "Codebase-User-JWT tok"},
		{"proxy_bearer", "Bearer tok"},
		{"trae_oauth", "Bearer tok"},
	}
	for _, tc := range cases {
		if got := AuthorizationHeaderValue(tc.kind, "tok"); got != tc.want {
			t.Fatalf("AuthorizationHeaderValue(%q) = %q, want %q", tc.kind, got, tc.want)
		}
	}
	if got := BaseURL("CN", ""); got != DefaultCNBaseURL {
		t.Fatalf("BaseURL(CN) = %q", got)
	}
	if got := BaseURL("i18n", ""); got != DefaultSGBaseURL {
		t.Fatalf("BaseURL(i18n) = %q", got)
	}
	if got := BaseURL("US", ""); got != DefaultUSBaseURL {
		t.Fatalf("BaseURL(US) = %q", got)
	}
	if got := BaseURL("CN", "https://custom.example/"); got != "https://custom.example" {
		t.Fatalf("BaseURL(override) = %q", got)
	}
}

func TestFetchModelsAndParseDetailParam(t *testing.T) {
	var gotAuth, gotAppID, gotVer, gotFn string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != ModelsEndpointPath {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		gotAuth = r.Header.Get("Authorization")
		gotAppID = r.Header.Get("X-App-Id")
		gotVer = r.Header.Get("X-IDE-Version-Code")
		body, _ := io.ReadAll(r.Body)
		gotFn = ojson.GetBytes(body, "function").String()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"config_info_list": [
				{
					"config_name": "Doubao-Seed-Code-UltraFast",
					"config_switch": true,
					"is_invisible_to_user": false,
					"context_window_tokens": {"dev": 256000, "max": 1000000},
					"display_config": {"display_name": "Seed-Code-UltraFast", "multimodal": true, "model_capability": "reasoning_model"},
					"model_detail_list": [
						{"model_name": "Doubao-Seed-Code-UltraFast__dev", "prompt_max_tokens": 224000, "max_tokens": 32000},
						{"model_name": "Doubao-Seed-Code-UltraFast__max", "prompt_max_tokens": 936000, "max_tokens": 64000}
					]
				},
				{
					"config_name": "gpt-5.4",
					"config_switch": true,
					"is_invisible_to_user": true,
					"display_config": {"display_name": "GPT-5.4"},
					"model_detail_list": [{"model_name": "gpt-5.4__dev"}]
				},
				{
					"config_name": "disabled-model",
					"config_switch": false,
					"display_config": {"display_name": "Disabled"},
					"model_detail_list": [{"model_name": "disabled-model__dev"}]
				}
			]
		}`))
	}))
	defer srv.Close()

	models, err := FetchModels(context.Background(), srv.Client(), ImportedAccount{
		AccessToken:    "jwt-123",
		CredentialKind: DefaultCredentialKind,
		BaseURL:        srv.URL,
	})
	if err != nil {
		t.Fatalf("FetchModels failed: %v", err)
	}
	if gotAuth != "Cloud-CLI-JWT jwt-123" || gotAppID != DefaultAppID || gotVer != DefaultVersionCode || gotFn != DefaultFunction {
		t.Fatalf("unexpected request metadata: auth=%q appID=%q ver=%q fn=%q", gotAuth, gotAppID, gotVer, gotFn)
	}
	if len(models) != 2 {
		t.Fatalf("len(models) = %d, want 2 (dev + max), got %+v", len(models), models)
	}
	if models[0].ID != "seed-code-ultrafast" || models[0].ModelName != "Doubao-Seed-Code-UltraFast__dev" || models[0].ContextLength != 256000 || models[0].MaxOutputTokens != 32000 || !models[0].Images {
		t.Fatalf("unexpected dev model: %+v", models[0])
	}
	if models[1].ID != "seed-code-ultrafast-max" || models[1].ModelName != "Doubao-Seed-Code-UltraFast__max" || models[1].ContextLength != 1000000 || models[1].MaxOutputTokens != 64000 {
		t.Fatalf("unexpected max model: %+v", models[1])
	}
}

func TestImportedAccountMetadataKeys(t *testing.T) {
	acc := ImportedAccount{
		AccessToken:    "jwt-abc",
		UserID:         "alice",
		Region:         "CN",
		CredentialKind: DefaultCredentialKind,
		LoginMethod:    DefaultLoginMethod,
		ExpiresAt:      "2030-01-01T00:00:00Z",
		Models: []RemoteModelEntry{
			{ID: "seed-code-ultrafast", ConfigName: "Doubao-Seed-Code-UltraFast", ModelName: "Doubao-Seed-Code-UltraFast__dev"},
		},
	}
	meta := acc.Metadata()
	if meta[KeyUserID] != "alice" || meta[KeyEmail] != "alice" {
		t.Fatalf("expected user_id and email to be alice, got user_id=%v email=%v", meta[KeyUserID], meta[KeyEmail])
	}
	if _, hasLegacyModels := meta["models"]; hasLegacyModels {
		t.Fatalf("metadata must not use generic 'models' key to avoid FileSynthesizer collision")
	}
	gotModels, ok := meta[KeyModels].([]RemoteModelEntry)
	if !ok || len(gotModels) != 1 || gotModels[0].ID != "seed-code-ultrafast" {
		t.Fatalf("expected %q metadata entry, got %#v", KeyModels, meta[KeyModels])
	}
}
