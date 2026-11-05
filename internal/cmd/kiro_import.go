// Package cmd contains CLI helpers. This file implements importing exported
// Kiro account JSON into the auth store as "kiro" credentials.
package cmd

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	kiroauth "github.com/router-for-me/CLIProxyAPI/v8/internal/auth/kiro"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/util"
	sdkAuth "github.com/router-for-me/CLIProxyAPI/v8/sdk/auth"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	log "github.com/sirupsen/logrus"
)

// DoKiroImport imports one or more Kiro accounts from a JSON file, verifies
// each one by refreshing its access token, and saves them as auth files.
func DoKiroImport(cfg *config.Config, path string) {
	if cfg == nil {
		cfg = &config.Config{}
	}
	if resolved, errResolve := util.ResolveAuthDir(cfg.AuthDir); errResolve == nil {
		cfg.AuthDir = resolved
	}
	data, errRead := os.ReadFile(strings.TrimSpace(path))
	if errRead != nil {
		log.Errorf("kiro-import: read file failed: %v", errRead)
		return
	}
	accounts, errParse := kiroauth.ParseImportJSON(data)
	if errParse != nil {
		log.Errorf("kiro-import: %v", errParse)
		return
	}
	store := sdkAuth.GetTokenStore()
	if setter, ok := store.(interface{ SetBaseDir(string) }); ok {
		setter.SetBaseDir(cfg.AuthDir)
	}
	imported := 0
	for i, acc := range accounts {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		client := util.SetProxy(&cfg.SDKConfig, &http.Client{Timeout: 30 * time.Second})
		token, errRefresh := kiroauth.RefreshToken(ctx, client, acc.Region, acc.ClientID, acc.ClientSecret, acc.RefreshToken)
		cancel()
		if errRefresh != nil {
			log.Errorf("kiro-import: account #%d (%s) failed token verification: %v", i+1, acc.Email, errRefresh)
			continue
		}
		acc.AccessToken = token.AccessToken
		if token.RefreshToken != "" {
			acc.RefreshToken = token.RefreshToken
		}
		acc.ExpiresAt = token.ExpiresAt.Format(time.RFC3339)

		id := acc.Email
		if id == "" {
			id = acc.ClientID
		}
		fileName := fmt.Sprintf("kiro-%s.json", sanitizeFilePart(id))
		metadata := acc.Metadata()
		metadata["last_refresh"] = time.Now().Format(time.RFC3339)
		label := acc.Email
		if label == "" {
			label = "kiro"
		}
		metadata["label"] = label
		record := &coreauth.Auth{
			ID:       fileName,
			Provider: kiroauth.ProviderKey,
			FileName: fileName,
			Label:    label,
			Metadata: metadata,
		}
		saved, errSave := store.Save(context.Background(), record)
		if errSave != nil {
			log.Errorf("kiro-import: save credential failed: %v", errSave)
			continue
		}
		imported++
		fmt.Printf("Kiro account imported: %s -> %s\n", label, saved)
	}
	if imported == 0 {
		log.Errorf("kiro-import: no account was imported")
		return
	}
	fmt.Printf("Imported %d Kiro account(s). Restart or keep the server running; auth files are hot-reloaded.\n", imported)
}
