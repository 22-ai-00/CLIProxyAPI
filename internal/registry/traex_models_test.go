package registry

import "testing"

func TestTraexModelsLookupAndMetadataOverride(t *testing.T) {
	models := GetTraexModels()
	if len(models) == 0 {
		t.Fatal("expected non-empty static traex models")
	}

	spec, ok := LookupTraexModel("Seed-Code-UltraFast")
	if !ok || spec.ConfigName != "Doubao-Seed-Code-UltraFast" || spec.ModelName != "Doubao-Seed-Code-UltraFast__dev" {
		t.Fatalf("LookupTraexModel(Seed-Code-UltraFast) = %+v, %v", spec, ok)
	}

	maxSpec, ok := LookupTraexModel("seed-code-ultrafast-max")
	if !ok || maxSpec.ModelName != "Doubao-Seed-Code-UltraFast__max" || maxSpec.ContextLength != 1000000 {
		t.Fatalf("LookupTraexModel(seed-code-ultrafast-max) = %+v, %v", maxSpec, ok)
	}

	byModelName, ok := LookupTraexModel("Doubao-Seed-Code-UltraFast__max")
	if !ok || byModelName.ID != "seed-code-ultrafast-max" {
		t.Fatalf("LookupTraexModel(backend model_name) = %+v, %v", byModelName, ok)
	}

	// Metadata-cached dynamic models under "traex_models" should take precedence
	// and support unknown future models without colliding with OAuth "models" aliases.
	meta := map[string]any{
		"traex_models": []any{
			map[string]any{
				"id":                "seed-future-10",
				"config_name":       "Doubao-Seed-Future-10",
				"model_name":        "Doubao-Seed-Future-10__dev",
				"display_name":      "Seed-Future-10",
				"owned_by":          "bytedance",
				"context_length":    512000,
				"max_output_tokens": 64000,
				"levels":            []any{"low", "high"},
				"images":            true,
			},
		},
		"models": []any{
			map[string]any{"name": "seed-future-10", "alias": "my-alias"},
		},
	}
	dynModels := TraexModelsFromMetadata(meta)
	if len(dynModels) != 1 || dynModels[0].ID != "seed-future-10" || dynModels[0].ContextLength != 512000 {
		t.Fatalf("TraexModelsFromMetadata = %+v", dynModels)
	}
	dynSpec, ok := LookupTraexModelFromMetadata(meta, "seed-future-10")
	if !ok || dynSpec.ConfigName != "Doubao-Seed-Future-10" || dynSpec.ModelName != "Doubao-Seed-Future-10__dev" {
		t.Fatalf("LookupTraexModelFromMetadata = %+v, %v", dynSpec, ok)
	}
	// Static fallback still works when a model isn't in metadata.
	if fallback, okFallback := LookupTraexModelFromMetadata(meta, "glm-5.4"); !okFallback || fallback.ModelName != "glm-5.4__dev" {
		t.Fatalf("expected static fallback for glm-5.4, got %+v, %v", fallback, okFallback)
	}

	// Legacy "models" key fallback works when entries contain config_name.
	legacyMeta := map[string]any{
		"models": []any{
			map[string]any{
				"id":          "legacy-seed-1",
				"config_name": "Legacy-Seed-1",
				"model_name":  "Legacy-Seed-1__dev",
			},
		},
	}
	if legacyModels := TraexModelsFromMetadata(legacyMeta); len(legacyModels) != 1 || legacyModels[0].ID != "legacy-seed-1" {
		t.Fatalf("expected legacy models fallback to work, got %+v", legacyModels)
	}

	// OAuth alias entries under "models" without config_name must be ignored and fall back to static models.
	aliasOnlyMeta := map[string]any{
		"models": []any{
			map[string]any{"name": "seed-code-ultrafast", "alias": "fast"},
		},
	}
	if aliasFallback := TraexModelsFromMetadata(aliasOnlyMeta); len(aliasFallback) != len(models) {
		t.Fatalf("expected static fallback when models holds only aliases, got %d models", len(aliasFallback))
	}

	// Channel lookup integration (without polluting global LookupStaticModelInfo).
	if ch := GetStaticModelDefinitionsByChannel("traex"); len(ch) != len(models) {
		t.Fatalf("GetStaticModelDefinitionsByChannel(traex) len = %d, want %d", len(ch), len(models))
	}
	if info := LookupStaticModelInfoByChannel("seed-code-ultrafast", "traex"); info == nil || info.ID != "seed-code-ultrafast" {
		t.Fatalf("LookupStaticModelInfoByChannel(seed-code-ultrafast, traex) = %+v", info)
	}
	if globalInfo := LookupStaticModelInfo("deepseek-v4-pro"); globalInfo != nil {
		t.Fatalf("LookupStaticModelInfo(deepseek-v4-pro) = %+v, want nil to avoid cross-provider pollution", globalInfo)
	}
}
