// Package cmd contains CLI helpers. This file implements importing TRAE CLI
// credentials (~/.trae/cli/auth.json) and direct Codebase Git SSH login for
// the "traex" provider.
package cmd

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	traexauth "github.com/router-for-me/CLIProxyAPI/v8/internal/auth/traex"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/util"
	sdkAuth "github.com/router-for-me/CLIProxyAPI/v8/sdk/auth"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	log "github.com/sirupsen/logrus"
)

// DoTraexImport imports one or more TRAE CLI accounts from a JSON file
// (such as ~/.trae/cli/auth.json), verifies each credential against
// /api/ide/v1/get_detail_param, and persists them into the auth store.
func DoTraexImport(cfg *config.Config, path string) {
	if cfg == nil {
		cfg = &config.Config{}
	}
	if resolved, errResolve := util.ResolveAuthDir(cfg.AuthDir); errResolve == nil {
		cfg.AuthDir = resolved
	}
	resolvedPath, errExpand := traexauth.ExpandPath(path)
	if errExpand != nil {
		log.Errorf("traex-import: %v", errExpand)
		return
	}
	if absPath, errAbs := filepath.Abs(resolvedPath); errAbs == nil {
		resolvedPath = absPath
	}
	data, errRead := os.ReadFile(resolvedPath)
	if errRead != nil {
		log.Errorf("traex-import: read file %s failed: %v", resolvedPath, errRead)
		return
	}
	accounts, errParse := traexauth.ParseImportJSON(data)
	if errParse != nil {
		log.Errorf("traex-import: %v", errParse)
		return
	}

	store := sdkAuth.GetTokenStore()
	if setter, ok := store.(interface{ SetBaseDir(string) }); ok {
		setter.SetBaseDir(cfg.AuthDir)
	}

	imported := 0
	for i, acc := range accounts {
		acc.SourceAuthPath = resolvedPath
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		client := util.SetProxy(&cfg.SDKConfig, &http.Client{Timeout: 30 * time.Second})
		models, errFetch := traexauth.FetchModels(ctx, client, acc)
		cancel()
		if errFetch != nil {
			log.Errorf("traex-import: account #%d (%s) failed verification: %v", i+1, acc.UserID, errFetch)
			continue
		}
		acc.Models = models

		id := acc.UserID
		if id == "" {
			id = fmt.Sprintf("account-%d", i+1)
		}
		fileName := fmt.Sprintf("traex-%s.json", sanitizeFilePart(id))
		metadata := acc.Metadata()
		metadata["last_refresh"] = time.Now().UTC().Format(time.RFC3339)
		metadata["label"] = id
		record := &coreauth.Auth{
			ID:       fileName,
			Provider: traexauth.ProviderKey,
			FileName: fileName,
			Label:    id,
			Metadata: metadata,
		}
		saved, errSave := store.Save(context.Background(), record)
		if errSave != nil {
			log.Errorf("traex-import: save credential failed: %v", errSave)
			continue
		}
		imported++
		fmt.Printf("TRAE CLI account imported: %s (%d model variants discovered) -> %s\n", id, len(models), saved)
	}
	if imported == 0 {
		log.Errorf("traex-import: no account was imported")
		return
	}
	fmt.Printf("Imported %d TRAE CLI account(s). Restart or keep the server running; auth files are hot-reloaded.\n", imported)
}

// DoTraexLogin authenticates directly via Codebase Git SSH, verifies the
// credential against the TRAE gateway, and saves it into the auth store.
func DoTraexLogin(cfg *config.Config, options *LoginOptions) {
	if cfg == nil {
		cfg = &config.Config{}
	}
	if resolved, errResolve := util.ResolveAuthDir(cfg.AuthDir); errResolve == nil {
		cfg.AuthDir = resolved
	}
	store := sdkAuth.GetTokenStore()
	if setter, ok := store.(interface{ SetBaseDir(string) }); ok {
		setter.SetBaseDir(cfg.AuthDir)
	}
	var loginOpts *sdkAuth.LoginOptions
	if options != nil {
		loginOpts = &sdkAuth.LoginOptions{
			NoBrowser:    options.NoBrowser,
			CallbackPort: options.CallbackPort,
			Prompt:       options.Prompt,
		}
	}
	authenticator := sdkAuth.NewTraexAuthenticator()
	record, errLogin := authenticator.Login(context.Background(), cfg, loginOpts)
	if errLogin != nil {
		log.Errorf("traex-login: %v", errLogin)
		return
	}
	saved, errSave := store.Save(context.Background(), record)
	if errSave != nil {
		log.Errorf("traex-login: save credential failed: %v", errSave)
		return
	}
	modelCount := 0
	if models, ok := record.Metadata[traexauth.KeyModels].([]traexauth.RemoteModelEntry); ok {
		modelCount = len(models)
	}
	fmt.Printf("TRAE CLI login succeeded: %s (%d model variants discovered) -> %s\n", record.Label, modelCount, saved)
}
