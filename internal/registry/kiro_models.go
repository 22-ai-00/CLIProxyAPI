package registry

import "strings"

// Kiro reasoning control styles. Kiro forwards provider-native fields through
// userInputMessage.additionalModelRequestFields, and the accepted shape depends
// on the upstream model family.
const (
	// KiroReasoningNone means the model accepts no reasoning fields.
	KiroReasoningNone = ""
	// KiroReasoningClaudeAdaptive accepts {"thinking":{"type":"adaptive"},"output_config":{"effort":...}}.
	KiroReasoningClaudeAdaptive = "claude-adaptive"
	// KiroReasoningEffort accepts {"reasoning":{"effort":...}}.
	KiroReasoningEffort = "reasoning-effort"
)

// KiroModelSpec describes one model exposed by the Kiro (Amazon Q Developer)
// backend together with the upstream identifier and reasoning controls.
type KiroModelSpec struct {
	// ID is the client-facing model identifier.
	ID string
	// UpstreamID is the Kiro modelId sent in generateAssistantResponse.
	UpstreamID string
	// DisplayName is the human-readable name.
	DisplayName string
	// OwnedBy is the model vendor.
	OwnedBy string
	// ContextLength is the maximum input token count.
	ContextLength int
	// MaxOutputTokens is the maximum completion token count.
	MaxOutputTokens int
	// Reasoning selects how reasoning settings are forwarded upstream.
	Reasoning string
	// Levels lists the accepted effort values.
	Levels []string
	// DisableType is the thinking.type used to turn reasoning off; empty means
	// the model cannot disable reasoning explicitly.
	DisableType string
	// Images reports whether image inputs are accepted.
	Images bool
}

var kiroClaudeLevelsFull = []string{"low", "medium", "high", "xhigh", "max"}
var kiroClaudeLevelsLegacy = []string{"low", "medium", "high", "max"}

// staticKiroModels mirrors ListAvailableModels for Kiro accounts.
// "auto" is exposed as "kiro-auto" because "auto" is a reserved routing alias.
var staticKiroModels = []KiroModelSpec{
	{ID: "kiro-auto", UpstreamID: "auto", DisplayName: "Kiro Auto", OwnedBy: "kiro", ContextLength: 1000000, MaxOutputTokens: 64000, Images: true},
	{ID: "claude-opus-5.5", UpstreamID: "claude-opus-5.5", DisplayName: "Claude Opus 5.5", OwnedBy: "anthropic", ContextLength: 1000000, MaxOutputTokens: 64000, Reasoning: KiroReasoningClaudeAdaptive, Levels: kiroClaudeLevelsFull, Images: true},
	{ID: "claude-sonnet-5.5", UpstreamID: "claude-sonnet-5.5", DisplayName: "Claude Sonnet 5.5", OwnedBy: "anthropic", ContextLength: 1000000, MaxOutputTokens: 64000, Reasoning: KiroReasoningClaudeAdaptive, Levels: kiroClaudeLevelsFull, DisableType: "between_tools", Images: true},
	{ID: "claude-haiku-5.5", UpstreamID: "claude-haiku-5.5", DisplayName: "Claude Haiku 5.5", OwnedBy: "anthropic", ContextLength: 1000000, MaxOutputTokens: 64000, Reasoning: KiroReasoningClaudeAdaptive, Levels: kiroClaudeLevelsFull, DisableType: "disabled", Images: true},
	{ID: "claude-opus-5", UpstreamID: "claude-opus-5", DisplayName: "Claude Opus 5", OwnedBy: "anthropic", ContextLength: 1000000, MaxOutputTokens: 64000, Reasoning: KiroReasoningClaudeAdaptive, Levels: kiroClaudeLevelsFull, DisableType: "disabled", Images: true},
	{ID: "claude-sonnet-5", UpstreamID: "claude-sonnet-5", DisplayName: "Claude Sonnet 5", OwnedBy: "anthropic", ContextLength: 1000000, MaxOutputTokens: 64000, Reasoning: KiroReasoningClaudeAdaptive, Levels: kiroClaudeLevelsFull, DisableType: "disabled", Images: true},
	{ID: "claude-opus-4.8", UpstreamID: "claude-opus-4.8", DisplayName: "Claude Opus 4.8", OwnedBy: "anthropic", ContextLength: 1000000, MaxOutputTokens: 64000, Reasoning: KiroReasoningClaudeAdaptive, Levels: kiroClaudeLevelsFull, DisableType: "disabled", Images: true},
	{ID: "claude-opus-4.7", UpstreamID: "claude-opus-4.7", DisplayName: "Claude Opus 4.7", OwnedBy: "anthropic", ContextLength: 1000000, MaxOutputTokens: 64000, Reasoning: KiroReasoningClaudeAdaptive, Levels: kiroClaudeLevelsFull, DisableType: "disabled", Images: true},
	{ID: "claude-opus-4.6", UpstreamID: "claude-opus-4.6", DisplayName: "Claude Opus 4.6", OwnedBy: "anthropic", ContextLength: 1000000, MaxOutputTokens: 64000, Reasoning: KiroReasoningClaudeAdaptive, Levels: kiroClaudeLevelsLegacy, DisableType: "disabled", Images: true},
	{ID: "claude-sonnet-4.6", UpstreamID: "claude-sonnet-4.6", DisplayName: "Claude Sonnet 4.6", OwnedBy: "anthropic", ContextLength: 1000000, MaxOutputTokens: 64000, Reasoning: KiroReasoningClaudeAdaptive, Levels: kiroClaudeLevelsLegacy, DisableType: "disabled", Images: true},
	{ID: "claude-opus-4.5", UpstreamID: "claude-opus-4.5", DisplayName: "Claude Opus 4.5", OwnedBy: "anthropic", ContextLength: 200000, MaxOutputTokens: 64000, Images: true},
	{ID: "claude-sonnet-4.5", UpstreamID: "claude-sonnet-4.5", DisplayName: "Claude Sonnet 4.5", OwnedBy: "anthropic", ContextLength: 200000, MaxOutputTokens: 64000, Images: true},
	{ID: "claude-haiku-4.5", UpstreamID: "claude-haiku-4.5", DisplayName: "Claude Haiku 4.5", OwnedBy: "anthropic", ContextLength: 200000, MaxOutputTokens: 64000, Images: true},
	{ID: "gpt-5.6-sol", UpstreamID: "gpt-5.6-sol", DisplayName: "GPT 5.6 Sol", OwnedBy: "openai", ContextLength: 986000, MaxOutputTokens: 64000, Reasoning: KiroReasoningEffort, Levels: []string{"none", "low", "medium", "high", "xhigh", "max"}, Images: true},
	{ID: "gpt-5.6-terra", UpstreamID: "gpt-5.6-terra", DisplayName: "GPT 5.6 Terra", OwnedBy: "openai", ContextLength: 986000, MaxOutputTokens: 64000, Reasoning: KiroReasoningEffort, Levels: []string{"none", "low", "medium", "high", "xhigh", "max"}, Images: true},
	{ID: "gpt-5.6-luna", UpstreamID: "gpt-5.6-luna", DisplayName: "GPT 5.6 Luna", OwnedBy: "openai", ContextLength: 986000, MaxOutputTokens: 64000, Reasoning: KiroReasoningEffort, Levels: []string{"none", "low", "medium", "high", "xhigh", "max"}, Images: true},
	{ID: "kimi-k3", UpstreamID: "kimi-k3", DisplayName: "Kimi K3", OwnedBy: "moonshot", ContextLength: 1000000, MaxOutputTokens: 64000, Reasoning: KiroReasoningEffort, Levels: []string{"low", "high", "max"}, Images: true},
	{ID: "deepseek-3.2", UpstreamID: "deepseek-3.2", DisplayName: "DeepSeek v3.2", OwnedBy: "deepseek", ContextLength: 164000, MaxOutputTokens: 64000},
	{ID: "minimax-m2.5", UpstreamID: "minimax-m2.5", DisplayName: "MiniMax M2.5", OwnedBy: "minimax", ContextLength: 196000, MaxOutputTokens: 64000},
	{ID: "minimax-m2.1", UpstreamID: "minimax-m2.1", DisplayName: "MiniMax M2.1", OwnedBy: "minimax", ContextLength: 196000, MaxOutputTokens: 64000},
	{ID: "glm-5", UpstreamID: "glm-5", DisplayName: "GLM 5", OwnedBy: "zhipu", ContextLength: 200000, MaxOutputTokens: 64000},
	{ID: "qwen3-coder-next", UpstreamID: "qwen3-coder-next", DisplayName: "Qwen3 Coder Next", OwnedBy: "qwen", ContextLength: 256000, MaxOutputTokens: 64000},
}

// GetKiroModels returns the model definitions served through Kiro credentials.
func GetKiroModels() []*ModelInfo {
	out := make([]*ModelInfo, 0, len(staticKiroModels))
	for i := range staticKiroModels {
		out = append(out, kiroModelInfo(&staticKiroModels[i]))
	}
	return out
}

func kiroModelInfo(spec *KiroModelSpec) *ModelInfo {
	info := &ModelInfo{
		ID:                  spec.ID,
		Object:              "model",
		OwnedBy:             spec.OwnedBy,
		Type:                kiroModelFamily(spec),
		DisplayName:         spec.DisplayName,
		ContextLength:       spec.ContextLength,
		MaxCompletionTokens: spec.MaxOutputTokens,
	}
	if spec.Reasoning != KiroReasoningNone {
		// ZeroAllowed is always true: the Kiro request builder drops the
		// thinking field for models that cannot disable reasoning explicitly.
		info.Thinking = &ThinkingSupport{
			ZeroAllowed:    true,
			DynamicAllowed: true,
			Levels:         append([]string(nil), spec.Levels...),
		}
	}
	return info
}

// kiroModelFamily reports the vendor family used by thinking validation, so
// Claude-format requests to non-Claude Kiro models clamp unsupported levels
// instead of failing strict same-family validation.
func kiroModelFamily(spec *KiroModelSpec) string {
	switch spec.OwnedBy {
	case "anthropic":
		return "claude"
	case "openai":
		return "openai"
	case "moonshot":
		return "kimi"
	default:
		return "kiro"
	}
}

// LookupKiroModel returns the Kiro model spec for a client-facing or upstream
// model identifier. The returned value is a copy.
func LookupKiroModel(modelID string) (KiroModelSpec, bool) {
	id := strings.ToLower(strings.TrimSpace(modelID))
	if id == "" {
		return KiroModelSpec{}, false
	}
	for i := range staticKiroModels {
		spec := staticKiroModels[i]
		if spec.ID == id || spec.UpstreamID == id {
			spec.Levels = append([]string(nil), spec.Levels...)
			return spec, true
		}
	}
	return KiroModelSpec{}, false
}

// LookupKiroModelInfo returns the ModelInfo for a Kiro model, or nil.
func LookupKiroModelInfo(modelID string) *ModelInfo {
	spec, ok := LookupKiroModel(modelID)
	if !ok {
		return nil
	}
	return kiroModelInfo(&spec)
}
