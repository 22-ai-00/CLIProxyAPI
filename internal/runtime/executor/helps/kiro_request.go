package helps

import (
	"fmt"
	"slices"
	"strings"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
)

const (
	// kiroOrigin is the client origin Kiro expects for IDE chat traffic.
	kiroOrigin = "AI_EDITOR"
	// kiroEmptyUserContent replaces empty user turns, which Kiro rejects.
	kiroEmptyUserContent = "Continue"
	// kiroMaxToolDescription bounds tool descriptions accepted by Kiro.
	kiroMaxToolDescription = 10000
)

// kiroTurn is one normalized conversation turn before Kiro serialization.
type kiroTurn struct {
	role        string
	text        []string
	images      []ojson.Result
	toolResults []ojson.Result
	toolUses    []ojson.Result
}

// BuildKiroRequest converts a Claude Messages payload (after translation and
// thinking normalization) into a Kiro generateAssistantResponse body. Callers
// apply user payload rules to the returned Kiro body afterwards, so the rules
// stay the final semantic barrier.
func BuildKiroRequest(claudeBody []byte, spec registry.KiroModelSpec, conversationID string) ([]byte, error) {
	root := ojson.ParseBytes(claudeBody)
	if !root.IsObject() {
		return nil, fmt.Errorf("kiro request: payload is not a JSON object")
	}

	turns := kiroCollectTurns(root.Get("messages"))
	if len(turns) == 0 {
		return nil, fmt.Errorf("kiro request: messages must not be empty")
	}
	if turns[0].role != "user" {
		turns = append([]*kiroTurn{{role: "user"}}, turns...)
	}
	if turns[len(turns)-1].role != "user" {
		// Kiro requires the current message to come from the user; treat a
		// trailing assistant turn (prefill) as history.
		turns = append(turns, &kiroTurn{role: "user", text: []string{kiroEmptyUserContent}})
	}
	if system := kiroSystemText(root.Get("system")); system != "" {
		turns[0].text = append([]string{system}, turns[0].text...)
	}

	doc := ojson.NewDocString(`{"conversationState":{"chatTriggerType":"MANUAL"}}`)
	if err := doc.Set("conversationState.conversationId", conversationID); err != nil {
		return nil, err
	}
	for _, turn := range turns[:len(turns)-1] {
		var item *ojson.Doc
		if turn.role == "user" {
			item = kiroUserMessageDoc(turn, spec.UpstreamID, "userInputMessage")
		} else {
			item = kiroAssistantMessageDoc(turn)
		}
		if err := doc.SetRawBytes("conversationState.history.-1", item.Bytes()); err != nil {
			return nil, err
		}
	}

	current := kiroUserMessageDoc(turns[len(turns)-1], spec.UpstreamID, "")
	if tools := kiroToolsDoc(root.Get("tools")); tools != nil {
		if err := current.SetRawBytes("userInputMessageContext.tools", tools.Bytes()); err != nil {
			return nil, err
		}
	}
	if extra := kiroAdditionalFieldsDoc(root, spec); extra != nil {
		if err := current.SetRawBytes("additionalModelRequestFields", extra.Bytes()); err != nil {
			return nil, err
		}
	}
	if err := doc.SetRawBytes("conversationState.currentMessage.userInputMessage", current.Bytes()); err != nil {
		return nil, err
	}
	return doc.Bytes(), nil
}

// kiroCollectTurns normalizes Claude messages into alternating turns.
func kiroCollectTurns(messages ojson.Result) []*kiroTurn {
	var turns []*kiroTurn
	for _, msg := range messages.Array() {
		role := msg.Get("role").String()
		if role != "user" && role != "assistant" {
			continue
		}
		var turn *kiroTurn
		if n := len(turns); n > 0 && turns[n-1].role == role {
			turn = turns[n-1]
		} else {
			turn = &kiroTurn{role: role}
			turns = append(turns, turn)
		}
		content := msg.Get("content")
		if content.Type == ojson.String {
			if text := content.String(); text != "" {
				turn.text = append(turn.text, text)
			}
			continue
		}
		for _, block := range content.Array() {
			switch block.Get("type").String() {
			case "text":
				if text := block.Get("text").String(); text != "" {
					turn.text = append(turn.text, text)
				}
			case "image":
				if role == "user" {
					turn.images = append(turn.images, block)
				}
			case "tool_result":
				if role == "user" {
					turn.toolResults = append(turn.toolResults, block)
				}
			case "tool_use":
				if role == "assistant" {
					turn.toolUses = append(turn.toolUses, block)
				}
			}
			// Thinking and redacted_thinking blocks are not replayed: Kiro has
			// no history field for them and accepts history without them.
		}
	}
	return turns
}

func kiroSystemText(system ojson.Result) string {
	if system.Type == ojson.String {
		return strings.TrimSpace(system.String())
	}
	var parts []string
	for _, block := range system.Array() {
		if text := strings.TrimSpace(block.Get("text").String()); text != "" {
			parts = append(parts, text)
		}
	}
	return strings.Join(parts, "\n\n")
}

// kiroUserMessageDoc builds a userInputMessage object. When wrapKey is not
// empty the object is wrapped as {wrapKey: {...}} for history entries.
func kiroUserMessageDoc(turn *kiroTurn, modelID, wrapKey string) *ojson.Doc {
	doc := ojson.NewDocString(`{}`)
	content := strings.Join(turn.text, "\n\n")
	if strings.TrimSpace(content) == "" && len(turn.toolResults) == 0 {
		content = kiroEmptyUserContent
	}
	_ = doc.Set("content", content)
	_ = doc.Set("modelId", modelID)
	_ = doc.Set("origin", kiroOrigin)
	for _, img := range turn.images {
		if item := kiroImageDoc(img); item != nil {
			_ = doc.SetRawBytes("images.-1", item.Bytes())
		}
	}
	for _, tr := range turn.toolResults {
		_ = doc.SetRawBytes("userInputMessageContext.toolResults.-1", kiroToolResultDoc(tr).Bytes())
	}
	if wrapKey == "" {
		return doc
	}
	wrapped := ojson.NewDocString(`{}`)
	_ = wrapped.SetRawBytes(wrapKey, doc.Bytes())
	return wrapped
}

func kiroAssistantMessageDoc(turn *kiroTurn) *ojson.Doc {
	doc := ojson.NewDocString(`{"assistantResponseMessage":{}}`)
	content := strings.Join(turn.text, "\n\n")
	if strings.TrimSpace(content) == "" {
		// Kiro rejects empty assistant content even when tool uses are present.
		content = "."
	}
	_ = doc.Set("assistantResponseMessage.content", content)
	for _, use := range turn.toolUses {
		item := ojson.NewDocString(`{}`)
		_ = item.Set("toolUseId", use.Get("id").String())
		_ = item.Set("name", use.Get("name").String())
		input := use.Get("input")
		if input.IsObject() {
			_ = item.SetRaw("input", input.Raw)
		} else {
			_ = item.SetRaw("input", `{}`)
		}
		_ = doc.SetRawBytes("assistantResponseMessage.toolUses.-1", item.Bytes())
	}
	return doc
}

func kiroImageDoc(block ojson.Result) *ojson.Doc {
	source := block.Get("source")
	if source.Get("type").String() != "base64" {
		return nil
	}
	data := source.Get("data").String()
	if data == "" {
		return nil
	}
	format := strings.TrimPrefix(strings.ToLower(source.Get("media_type").String()), "image/")
	if format == "jpg" {
		format = "jpeg"
	}
	if format == "" {
		format = "png"
	}
	doc := ojson.NewDocString(`{}`)
	_ = doc.Set("format", format)
	_ = doc.Set("source.bytes", data)
	return doc
}

func kiroToolResultDoc(block ojson.Result) *ojson.Doc {
	doc := ojson.NewDocString(`{}`)
	_ = doc.Set("toolUseId", block.Get("tool_use_id").String())
	status := "success"
	if block.Get("is_error").Bool() {
		status = "error"
	}
	_ = doc.Set("status", status)
	_ = doc.Set("content.0.text", kiroToolResultText(block.Get("content")))
	return doc
}

func kiroToolResultText(content ojson.Result) string {
	if content.Type == ojson.String {
		if text := content.String(); text != "" {
			return text
		}
		return "(empty)"
	}
	var parts []string
	for _, block := range content.Array() {
		switch block.Get("type").String() {
		case "text":
			parts = append(parts, block.Get("text").String())
		case "image":
			parts = append(parts, "[image omitted]")
		}
	}
	text := strings.Join(parts, "\n")
	if strings.TrimSpace(text) == "" {
		return "(empty)"
	}
	return text
}

// kiroToolsDoc converts Claude tool definitions into Kiro toolSpecification
// entries. Server tools without an input schema are skipped.
func kiroToolsDoc(tools ojson.Result) *ojson.Doc {
	if !tools.IsArray() {
		return nil
	}
	doc := ojson.NewDocString(`[]`)
	count := 0
	for _, tool := range tools.Array() {
		name := tool.Get("name").String()
		schema := tool.Get("input_schema")
		if name == "" || !schema.IsObject() {
			continue
		}
		description := strings.TrimSpace(tool.Get("description").String())
		if description == "" {
			description = name
		}
		if len(description) > kiroMaxToolDescription {
			description = description[:kiroMaxToolDescription]
		}
		item := ojson.NewDocString(`{"toolSpecification":{}}`)
		_ = item.Set("toolSpecification.name", name)
		_ = item.Set("toolSpecification.description", description)
		_ = item.SetRaw("toolSpecification.inputSchema.json", schema.Raw)
		_ = doc.SetRawBytes("-1", item.Bytes())
		count++
	}
	if count == 0 {
		return nil
	}
	return doc
}

// kiroAdditionalFieldsDoc maps Claude thinking settings to the reasoning
// fields accepted by the Kiro model family. It returns nil when nothing
// should be sent.
func kiroAdditionalFieldsDoc(root ojson.Result, spec registry.KiroModelSpec) *ojson.Doc {
	thinkingType := root.Get("thinking.type").String()
	if spec.Reasoning == registry.KiroReasoningNone || thinkingType == "" {
		return nil
	}
	enabled := thinkingType != "disabled"
	effort := strings.ToLower(root.Get("output_config.effort").String())
	if effort == "" && enabled {
		effort = kiroEffortFromBudget(root.Get("thinking.budget_tokens").Int())
	}
	if !slices.Contains(spec.Levels, effort) {
		effort = ""
	}

	doc := ojson.NewDocString(`{}`)
	switch spec.Reasoning {
	case registry.KiroReasoningClaudeAdaptive:
		if !enabled {
			if spec.DisableType == "" {
				return nil
			}
			_ = doc.Set("thinking.type", spec.DisableType)
			return doc
		}
		_ = doc.Set("thinking.type", "adaptive")
		_ = doc.Set("thinking.display", "summarized")
		if effort != "" {
			_ = doc.Set("output_config.effort", effort)
		}
	case registry.KiroReasoningEffort:
		if !enabled {
			if !slices.Contains(spec.Levels, "none") {
				return nil
			}
			effort = "none"
		}
		if effort == "" {
			return nil
		}
		_ = doc.Set("reasoning.effort", effort)
	default:
		return nil
	}
	return doc
}

// kiroEffortFromBudget maps a Claude thinking budget to an effort level.
func kiroEffortFromBudget(budget int64) string {
	switch {
	case budget <= 0:
		return ""
	case budget <= 4096:
		return "low"
	case budget <= 16384:
		return "medium"
	default:
		return "high"
	}
}
