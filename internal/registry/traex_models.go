package registry

import (
	"encoding/json"
	"strings"
)

// TraexModelSpec describes one model variant exposed by the TRAE CLI (traex) gateway.
type TraexModelSpec struct {
	// ID is the client-facing lowercase model identifier.
	ID string `json:"id"`
	// ConfigName is the TRAE config_name sent in TraeChatRequest.
	ConfigName string `json:"config_name"`
	// ModelName is the TRAE backend model_name (e.g., Doubao-Seed-Code-UltraFast__dev).
	ModelName string `json:"model_name"`
	// DisplayName is the human-readable model name.
	DisplayName string `json:"display_name"`
	// OwnedBy is the model vendor.
	OwnedBy string `json:"owned_by"`
	// ContextLength is the maximum input context window in tokens.
	ContextLength int `json:"context_length"`
	// MaxOutputTokens is the maximum completion token count.
	MaxOutputTokens int `json:"max_output_tokens"`
	// Levels lists the accepted discrete reasoning_effort levels.
	Levels []string `json:"levels,omitempty"`
	// Images reports whether multimodal image inputs are supported.
	Images bool `json:"images"`
}

var (
	traexLevelsMax = []string{"low", "medium", "high", "max"}
	traexLevelsGPT = []string{"low", "medium", "high", "xhigh"}
)

// staticTraexModels mirrors the visible models returned by TRAE CLI's
// /api/ide/v1/get_detail_param endpoint, including extended-context -max variants.
//
// Synced against the live CN gateway catalog on 2026-12-21 and verified with
// direct llm_raw_chat probes. The gpt-5.6-*, DeepSeek-V4-Pro and
// Doubao-Seed-2.1-Pro configs were removed upstream (the gateway rejects them
// with code 4001 "app is not found"), and glm-5.1 is still advertised by
// get_detail_param but its router returns 404 "Model 'glm5.1' not found", so
// it is intentionally omitted. Seed-2.2-Turbo and DeepSeek-V4.1-Flash-1214 are
// the newly advertised replacements.
var staticTraexModels = []TraexModelSpec{
	// Seed / Doubao family
	{ID: "seed-2.2-turbo", ConfigName: "doubao-seed-2.2-turbo", ModelName: "doubao-seed-2.2-turbo__dev", DisplayName: "Seed-2.2-Turbo", OwnedBy: "bytedance", ContextLength: 256000, MaxOutputTokens: 32000, Levels: traexLevelsMax, Images: true},
	{ID: "seed-2.2-turbo-max", ConfigName: "doubao-seed-2.2-turbo", ModelName: "doubao-seed-2.2-turbo__max", DisplayName: "Seed-2.2-Turbo Max", OwnedBy: "bytedance", ContextLength: 1000000, MaxOutputTokens: 64000, Levels: traexLevelsMax, Images: true},
	{ID: "seed-code-ultrafast", ConfigName: "Doubao-Seed-Code-UltraFast", ModelName: "Doubao-Seed-Code-UltraFast__dev", DisplayName: "Seed-Code-UltraFast", OwnedBy: "bytedance", ContextLength: 256000, MaxOutputTokens: 32000, Levels: traexLevelsMax, Images: true},
	{ID: "seed-code-ultrafast-max", ConfigName: "Doubao-Seed-Code-UltraFast", ModelName: "Doubao-Seed-Code-UltraFast__max", DisplayName: "Seed-Code-UltraFast Max", OwnedBy: "bytedance", ContextLength: 1000000, MaxOutputTokens: 64000, Levels: traexLevelsMax, Images: true},
	{ID: "seed-evolving", ConfigName: "Doubao-Seed-Evolving", ModelName: "Doubao-Seed-Evolving__dev", DisplayName: "Seed-Evolving", OwnedBy: "bytedance", ContextLength: 1000000, MaxOutputTokens: 64000, Levels: traexLevelsMax, Images: true},
	{ID: "seed-2.1-turbo", ConfigName: "Doubao-Seed-2.1-Turbo", ModelName: "Doubao-Seed-2.1-Turbo__dev", DisplayName: "Seed-2.1-Turbo", OwnedBy: "bytedance", ContextLength: 200000, MaxOutputTokens: 32000, Levels: traexLevelsMax, Images: true},
	{ID: "seed-dogfooding-2.0", ConfigName: "Seed-Dogfooding-2.0", ModelName: "Seed-Dogfooding-2.0__dev", DisplayName: "Seed-Dogfooding-2.0", OwnedBy: "bytedance", ContextLength: 200000, MaxOutputTokens: 16000, Levels: traexLevelsMax, Images: true},
	{ID: "seed-code", ConfigName: "Doubao-Seed-Code", ModelName: "Doubao-Seed-Code__dev", DisplayName: "Seed-Code", OwnedBy: "bytedance", ContextLength: 116000, MaxOutputTokens: 16000, Images: true},
	{ID: "seed-code-max", ConfigName: "Doubao-Seed-Code", ModelName: "Doubao-Seed-Code__max", DisplayName: "Seed-Code Max", OwnedBy: "bytedance", ContextLength: 200000, MaxOutputTokens: 16000, Images: true},

	// DeepSeek family
	{ID: "deepseek-v4.1-flash-1214", ConfigName: "deepseek-v4.1-flash-1214", ModelName: "deepseek-v4.1-flash-1214__dev", DisplayName: "DeepSeek-V4.1-Flash-1214", OwnedBy: "deepseek", ContextLength: 200000, MaxOutputTokens: 32000, Levels: traexLevelsMax, Images: true},
	{ID: "deepseek-v4.1-flash-1214-max", ConfigName: "deepseek-v4.1-flash-1214", ModelName: "deepseek-v4.1-flash-1214__max", DisplayName: "DeepSeek-V4.1-Flash-1214 Max", OwnedBy: "deepseek", ContextLength: 1000000, MaxOutputTokens: 64000, Levels: traexLevelsMax, Images: true},

	// GLM family
	{ID: "glm-5.4", ConfigName: "glm-5.4", ModelName: "glm-5.4__dev", DisplayName: "GLM-5.4", OwnedBy: "zhipu", ContextLength: 200000, MaxOutputTokens: 32000, Levels: traexLevelsMax, Images: true},
	{ID: "glm-5.4-max", ConfigName: "glm-5.4", ModelName: "glm-5.4__max", DisplayName: "GLM-5.4 Max", OwnedBy: "zhipu", ContextLength: 1000000, MaxOutputTokens: 64000, Levels: traexLevelsMax, Images: true},

	// GPT family
	{ID: "gpt-6.2-astra", ConfigName: "gpt-6.2-astra", ModelName: "gpt-6.2-astra__dev", DisplayName: "GPT-6.2-Astra", OwnedBy: "openai", ContextLength: 272000, MaxOutputTokens: 32000, Levels: traexLevelsGPT, Images: true},
	{ID: "gpt-6.2-astra-max", ConfigName: "gpt-6.2-astra", ModelName: "gpt-6.2-astra__max", DisplayName: "GPT-6.2-Astra Max", OwnedBy: "openai", ContextLength: 1000000, MaxOutputTokens: 64000, Levels: traexLevelsGPT, Images: true},
	{ID: "gpt-6.2-sol", ConfigName: "gpt-6.2-sol", ModelName: "gpt-6.2-sol__dev", DisplayName: "GPT-6.2-Sol", OwnedBy: "openai", ContextLength: 475000, MaxOutputTokens: 32000, Levels: traexLevelsGPT, Images: true},
	{ID: "gpt-6.2-sol-max", ConfigName: "gpt-6.2-sol", ModelName: "gpt-6.2-sol__max", DisplayName: "GPT-6.2-Sol Max", OwnedBy: "openai", ContextLength: 1000000, MaxOutputTokens: 64000, Levels: traexLevelsGPT, Images: true},
	{ID: "gpt-6.1-sol", ConfigName: "gpt-6.1-sol", ModelName: "gpt-6.1-sol__dev", DisplayName: "GPT-6.1-Sol", OwnedBy: "openai", ContextLength: 475000, MaxOutputTokens: 32000, Levels: traexLevelsGPT, Images: true},
	{ID: "gpt-6.1-sol-max", ConfigName: "gpt-6.1-sol", ModelName: "gpt-6.1-sol__max", DisplayName: "GPT-6.1-Sol Max", OwnedBy: "openai", ContextLength: 1000000, MaxOutputTokens: 64000, Levels: traexLevelsGPT, Images: true},
	{ID: "gpt-6-astra", ConfigName: "gpt-6-astra", ModelName: "gpt-6-astra__dev", DisplayName: "GPT-6-Astra", OwnedBy: "openai", ContextLength: 272000, MaxOutputTokens: 32000, Levels: traexLevelsGPT, Images: true},
	{ID: "gpt-6-astra-max", ConfigName: "gpt-6-astra", ModelName: "gpt-6-astra__max", DisplayName: "GPT-6-Astra Max", OwnedBy: "openai", ContextLength: 1000000, MaxOutputTokens: 64000, Levels: traexLevelsGPT, Images: true},
}

// GetTraexModels returns the static model definitions served through traex credentials.
func GetTraexModels() []*ModelInfo {
	out := make([]*ModelInfo, 0, len(staticTraexModels))
	for i := range staticTraexModels {
		out = append(out, traexModelInfo(&staticTraexModels[i]))
	}
	return out
}

// TraexModelsFromMetadata returns model definitions cached in auth metadata
// (populated from /api/ide/v1/get_detail_param), falling back to the static catalog.
func TraexModelsFromMetadata(meta map[string]any) []*ModelInfo {
	specs := parseTraexMetadataModels(meta)
	if len(specs) == 0 {
		return GetTraexModels()
	}
	out := make([]*ModelInfo, 0, len(specs))
	for i := range specs {
		out = append(out, traexModelInfo(&specs[i]))
	}
	return out
}

// LookupTraexModel returns the static TraexModelSpec matching a client-facing ID,
// display name, config_name, or backend model_name.
func LookupTraexModel(modelID string) (TraexModelSpec, bool) {
	return lookupTraexSpecInList(staticTraexModels, modelID)
}

// LookupTraexModelFromMetadata searches auth metadata cached models first and
// falls back to the static catalog.
func LookupTraexModelFromMetadata(meta map[string]any, modelID string) (TraexModelSpec, bool) {
	if specs := parseTraexMetadataModels(meta); len(specs) > 0 {
		if spec, ok := lookupTraexSpecInList(specs, modelID); ok {
			return spec, true
		}
	}
	return LookupTraexModel(modelID)
}

// LookupTraexModelInfo returns the ModelInfo for a traex model, or nil.
func LookupTraexModelInfo(modelID string) *ModelInfo {
	spec, ok := LookupTraexModel(modelID)
	if !ok {
		return nil
	}
	return traexModelInfo(&spec)
}

// LookupTraexModelInfoFromMetadata returns the ModelInfo for a traex model,
// checking dynamically cached models in meta before falling back to static definitions.
func LookupTraexModelInfoFromMetadata(meta map[string]any, modelID string) *ModelInfo {
	spec, ok := LookupTraexModelFromMetadata(meta, modelID)
	if !ok {
		return nil
	}
	return traexModelInfo(&spec)
}

func lookupTraexSpecInList(list []TraexModelSpec, modelID string) (TraexModelSpec, bool) {
	id := strings.ToLower(strings.TrimSpace(modelID))
	if id == "" {
		return TraexModelSpec{}, false
	}
	// First pass: exact ID, DisplayName, or backend ModelName match.
	for i := range list {
		spec := list[i]
		if strings.ToLower(spec.ID) == id ||
			strings.ToLower(spec.DisplayName) == id ||
			strings.ToLower(spec.ModelName) == id {
			spec.Levels = append([]string(nil), spec.Levels...)
			return spec, true
		}
	}
	// Second pass: ConfigName match (prefers standard __dev variant listed first).
	for i := range list {
		spec := list[i]
		if strings.ToLower(spec.ConfigName) == id {
			spec.Levels = append([]string(nil), spec.Levels...)
			return spec, true
		}
	}
	return TraexModelSpec{}, false
}

func parseTraexMetadataModels(meta map[string]any) []TraexModelSpec {
	if meta == nil {
		return nil
	}
	// Prefer dedicated "traex_models" key (avoids collision with FileSynthesizer's
	// per-account "models" alias/openapi_models parsing), with fallback to legacy
	// "models" entries that carry a TRAE config_name.
	for _, key := range []string{"traex_models", "models"} {
		if specs := parseTraexMetadataModelValue(meta[key]); len(specs) > 0 {
			return specs
		}
	}
	return nil
}

func parseTraexMetadataModelValue(raw any) []TraexModelSpec {
	if raw == nil {
		return nil
	}
	data, err := json.Marshal(raw)
	if err != nil || len(data) == 0 {
		return nil
	}
	var specs []TraexModelSpec
	if errUnmarshal := json.Unmarshal(data, &specs); errUnmarshal != nil {
		return nil
	}
	filtered := make([]TraexModelSpec, 0, len(specs))
	for _, s := range specs {
		if strings.TrimSpace(s.ID) == "" || strings.TrimSpace(s.ConfigName) == "" {
			continue
		}
		if strings.TrimSpace(s.ModelName) == "" {
			s.ModelName = s.ConfigName + "__dev"
		}
		filtered = append(filtered, s)
	}
	return filtered
}

func traexModelInfo(spec *TraexModelSpec) *ModelInfo {
	info := &ModelInfo{
		ID:                  spec.ID,
		Object:              "model",
		OwnedBy:             spec.OwnedBy,
		Type:                traexModelFamily(spec),
		DisplayName:         spec.DisplayName,
		ContextLength:       spec.ContextLength,
		MaxCompletionTokens: spec.MaxOutputTokens,
	}
	if len(spec.Levels) > 0 {
		info.Thinking = &ThinkingSupport{
			ZeroAllowed:    true,
			DynamicAllowed: true,
			Levels:         append([]string(nil), spec.Levels...),
		}
	}
	return info
}

func traexModelFamily(spec *TraexModelSpec) string {
	switch spec.OwnedBy {
	case "openai":
		return "openai"
	case "anthropic":
		return "claude"
	default:
		return "traex"
	}
}
