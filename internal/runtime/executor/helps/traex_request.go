package helps

import (
	"fmt"
	"strings"

	"github.com/MoeForge/moego/ojson"
	traexauth "github.com/router-for-me/CLIProxyAPI/v8/internal/auth/traex"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
)

// BuildTraexRequestDoc converts an OpenAI Chat Completions payload (after
// client translation and thinking normalization) into a TRAE llm_raw_chat
// request document. Callers apply user payload rules to the returned *ojson.Doc
// before serializing it once at exit.
func BuildTraexRequestDoc(openAIBody []byte, spec registry.TraexModelSpec, fn, sessionID string) (*ojson.Doc, error) {
	root := ojson.ParseBytes(openAIBody)
	if !root.IsObject() {
		return nil, fmt.Errorf("traex request: payload is not a JSON object")
	}
	messages := root.Get("messages")
	if !messages.Exists() || !messages.IsArray() || len(messages.Array()) == 0 {
		return nil, fmt.Errorf("traex request: messages must not be empty")
	}

	if strings.TrimSpace(fn) == "" {
		fn = traexauth.DefaultFunction
	}
	doc := ojson.NewDocString(`{"messages":[],"is_preset":false}`)
	if err := doc.Set("function", fn); err != nil {
		return nil, err
	}
	if err := doc.Set("config_name", spec.ConfigName); err != nil {
		return nil, err
	}
	if err := doc.Set("model_name", spec.ModelName); err != nil {
		return nil, err
	}
	if sessionID != "" {
		if err := doc.Set("session_id", sessionID); err != nil {
			return nil, err
		}
		if err := doc.Set("conversation_id", sessionID); err != nil {
			return nil, err
		}
	}

	var lastUserText string
	msgCount := 0
	for _, msg := range messages.Array() {
		role := normalizeTraexRole(msg.Get("role").String())
		if role == "" {
			continue
		}
		msgDoc, textSummary := buildTraexMessageDoc(msg, role)
		if err := doc.SetRawBytes("messages.-1", msgDoc.Bytes()); err != nil {
			return nil, err
		}
		msgCount++
		if role == "user" && textSummary != "" {
			lastUserText = textSummary
		}
	}
	if msgCount == 0 {
		return nil, fmt.Errorf("traex request: no supported messages found")
	}
	if err := doc.Set("user_input", lastUserText); err != nil {
		return nil, err
	}

	if toolsDoc := buildTraexToolsDoc(root.Get("tools")); toolsDoc != nil {
		if err := doc.SetRawBytes("tools", toolsDoc.Bytes()); err != nil {
			return nil, err
		}
	}

	if tc := root.Get("tool_choice"); tc.Exists() && tc.Type != ojson.Null {
		if choice := normalizeTraexToolChoice(tc); choice != "" {
			if err := doc.Set("tool_choice", choice); err != nil {
				return nil, err
			}
		}
	}

	if ptc := root.Get("parallel_tool_calls"); ptc.Exists() && (ptc.Type == ojson.True || ptc.Type == ojson.False) {
		if err := doc.Set("parallel_tool_calls", ptc.Bool()); err != nil {
			return nil, err
		}
	}

	maxTokens := root.Get("max_completion_tokens").Int()
	if maxTokens <= 0 {
		maxTokens = root.Get("max_tokens").Int()
	}
	if maxTokens > 0 {
		if err := doc.Set("max_tokens", maxTokens); err != nil {
			return nil, err
		}
	}

	if effort := strings.TrimSpace(root.Get("reasoning_effort").String()); effort != "" {
		if err := doc.Set("reasoning_effort", effort); err != nil {
			return nil, err
		}
	}

	if rf := root.Get("response_format"); rf.Exists() && rf.IsObject() {
		if err := doc.SetRaw("response_format", rf.Raw); err != nil {
			return nil, err
		}
	}

	return doc, nil
}

func normalizeTraexRole(role string) string {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "system", "developer":
		return "system"
	case "user":
		return "user"
	case "assistant":
		return "assistant"
	case "tool":
		return "tool"
	default:
		return ""
	}
}

func buildTraexMessageDoc(msg ojson.Result, role string) (*ojson.Doc, string) {
	msgDoc := ojson.NewDocString(`{"content":[]}`)
	_ = msgDoc.Set("role", role)

	if name := strings.TrimSpace(msg.Get("name").String()); name != "" {
		_ = msgDoc.Set("name", name)
	}
	if role == "tool" {
		if tcID := strings.TrimSpace(msg.Get("tool_call_id").String()); tcID != "" {
			_ = msgDoc.Set("tool_call_id", tcID)
		}
	}

	content := msg.Get("content")
	var textParts []string
	contentCount := 0
	switch {
	case content.Type == ojson.String:
		txt := content.String()
		if txt != "" || role != "assistant" || !msg.Get("tool_calls").IsArray() || len(msg.Get("tool_calls").Array()) == 0 {
			part := ojson.NewDocString(`{"type":"text"}`)
			_ = part.Set("text", txt)
			_ = msgDoc.SetRawBytes("content.-1", part.Bytes())
			contentCount++
		}
		if txt != "" {
			textParts = append(textParts, txt)
		}
	case content.IsArray():
		for _, item := range content.Array() {
			partDoc, textVal := buildTraexContentPartDoc(item)
			if partDoc == nil {
				continue
			}
			_ = msgDoc.SetRawBytes("content.-1", partDoc.Bytes())
			contentCount++
			if textVal != "" {
				textParts = append(textParts, textVal)
			}
		}
	}

	if role == "assistant" {
		if tcs := msg.Get("tool_calls"); tcs.Exists() && tcs.IsArray() && len(tcs.Array()) > 0 {
			tcIndex := 0
			for _, tc := range tcs.Array() {
				tcDoc := buildTraexToolCallDoc(tc, tcIndex)
				if tcDoc == nil {
					continue
				}
				_ = msgDoc.SetRawBytes("tool_calls.-1", tcDoc.Bytes())
				tcIndex++
			}
		}
	}

	if contentCount == 0 && (role != "assistant" || !msg.Get("tool_calls").IsArray() || len(msg.Get("tool_calls").Array()) == 0) {
		part := ojson.NewDocString(`{"type":"text","text":""}`)
		_ = msgDoc.SetRawBytes("content.-1", part.Bytes())
	}

	return msgDoc, strings.Join(textParts, "\n")
}

func buildTraexContentPartDoc(item ojson.Result) (*ojson.Doc, string) {
	if item.Type == ojson.String {
		txt := item.String()
		part := ojson.NewDocString(`{"type":"text"}`)
		_ = part.Set("text", txt)
		return part, txt
	}
	if !item.IsObject() {
		return nil, ""
	}
	kind := strings.ToLower(strings.TrimSpace(item.Get("type").String()))
	switch kind {
	case "text", "input_text", "output_text":
		txt := item.Get("text").String()
		part := ojson.NewDocString(`{"type":"text"}`)
		_ = part.Set("text", txt)
		return part, txt
	case "image_url", "input_image":
		url := ""
		detail := ""
		img := item.Get("image_url")
		switch {
		case img.Type == ojson.String:
			url = strings.TrimSpace(img.String())
		case img.IsObject():
			url = strings.TrimSpace(img.Get("url").String())
			detail = strings.TrimSpace(img.Get("detail").String())
		}
		if url == "" {
			url = strings.TrimSpace(item.Get("url").String())
		}
		if url == "" {
			return nil, ""
		}
		part := ojson.NewDocString(`{"type":"image_url","image_url":{}}`)
		_ = part.Set("image_url.url", url)
		if detail != "" {
			_ = part.Set("image_url.detail", detail)
		}
		return part, ""
	default:
		if txt := item.Get("text").String(); txt != "" {
			part := ojson.NewDocString(`{"type":"text"}`)
			_ = part.Set("text", txt)
			return part, txt
		}
		return nil, ""
	}
}

func buildTraexToolCallDoc(tc ojson.Result, fallbackIndex int) *ojson.Doc {
	if !tc.IsObject() {
		return nil
	}
	fn := tc.Get("function")
	if !fn.Exists() || !fn.IsObject() {
		fn = tc.Get("function_call")
	}
	name := strings.TrimSpace(fn.Get("name").String())
	if name == "" {
		return nil
	}
	args := fn.Get("arguments").String()
	if fn.Get("arguments").IsObject() || fn.Get("arguments").IsArray() {
		args = fn.Get("arguments").Raw
	}
	if strings.TrimSpace(args) == "" {
		args = "{}"
	}
	idx := fallbackIndex
	if idxVal := tc.Get("index"); idxVal.Exists() && idxVal.Type == ojson.Number {
		idx = int(idxVal.Int())
	}
	tcDoc := ojson.NewDocString(`{"type":"function","function_call":{}}`)
	_ = tcDoc.Set("index", idx)
	if id := strings.TrimSpace(tc.Get("id").String()); id != "" {
		_ = tcDoc.Set("id", id)
	}
	if typ := strings.TrimSpace(tc.Get("type").String()); typ != "" {
		_ = tcDoc.Set("type", typ)
	}
	_ = tcDoc.Set("function_call.name", name)
	_ = tcDoc.Set("function_call.arguments", args)
	return tcDoc
}

func buildTraexToolsDoc(tools ojson.Result) *ojson.Doc {
	if !tools.Exists() || !tools.IsArray() || len(tools.Array()) == 0 {
		return nil
	}
	out := ojson.NewDocString(`[]`)
	count := 0
	for _, tool := range tools.Array() {
		if !tool.IsObject() {
			continue
		}
		fn := tool.Get("function")
		if !fn.Exists() || !fn.IsObject() {
			if strings.TrimSpace(tool.Get("name").String()) != "" {
				fn = tool
			} else {
				continue
			}
		}
		name := strings.TrimSpace(fn.Get("name").String())
		if name == "" {
			continue
		}
		paramsStr := `{"type":"object","properties":{}}`
		params := fn.Get("parameters")
		if !params.Exists() || params.Type == ojson.Null {
			params = fn.Get("input_schema")
		}
		if params.Exists() && params.Type != ojson.Null {
			switch {
			case params.Type == ojson.String:
				if trimmed := strings.TrimSpace(params.String()); trimmed != "" {
					paramsStr = trimmed
				}
			case params.IsObject() || params.IsArray():
				if trimmed := strings.TrimSpace(params.Raw); trimmed != "" {
					paramsStr = trimmed
				}
			}
		}
		item := ojson.NewDocString(`{"type":"function","function":{}}`)
		_ = item.Set("function.name", name)
		if desc := fn.Get("description").String(); desc != "" {
			_ = item.Set("function.description", desc)
		}
		// TRAE's llm_raw_chat backend expects tools[].function.parameters as a
		// JSON-encoded string rather than an inline object (an object returns 400).
		_ = item.Set("function.parameters", paramsStr)
		_ = out.SetRawBytes("-1", item.Bytes())
		count++
	}
	if count == 0 {
		return nil
	}
	return out
}

func normalizeTraexToolChoice(tc ojson.Result) string {
	switch {
	case tc.Type == ojson.String:
		return strings.TrimSpace(tc.String())
	case tc.IsObject():
		// TraeChatRequest.tool_choice is a string; map structured named-tool
		// choices to "required" so the request is accepted instead of 400.
		if strings.EqualFold(strings.TrimSpace(tc.Get("type").String()), "none") {
			return "none"
		}
		if strings.EqualFold(strings.TrimSpace(tc.Get("type").String()), "auto") {
			return "auto"
		}
		return "required"
	default:
		return ""
	}
}
