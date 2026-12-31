package model

import (
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
)

func SetRequestAuditQuestionPreview(audit *RequestAudit, payload map[string]any) {
	if audit == nil {
		return
	}
	question := auditQuestionText(payload, audit.RoutePath, false)
	preview := auditQuestionPreview(question)
	audit.QuestionTextPreview = &preview
}

func auditQuestionPreview(question string) string {
	// PostgreSQL text columns cannot store NUL. Keep the original in the JSON.
	return strings.ReplaceAll(buildRequestAuditTextPreview(question), "\x00", "\uFFFD")
}

// Truncation appends "..." after the 240th rune. A short question ending in
// a literal ellipsis is still complete. Read the source for possible NULs.
func (audit *RequestAudit) HasCompleteQuestionPreview() bool {
	return audit.QuestionTextPreview != nil &&
		utf8.RuneCountInString(*audit.QuestionTextPreview) <= requestAuditTextPreviewRuneLimit &&
		!strings.ContainsRune(*audit.QuestionTextPreview, utf8.RuneError)
}

// QuestionText reads only the captured client request. Historical records may
// have a filtered decoded body alongside the original wire text.
func (audit *RequestAudit) QuestionText() string {
	if audit.RequestPayload == "" && audit.HasCompleteQuestionPreview() {
		return *audit.QuestionTextPreview
	}
	var payload map[string]any
	if audit.RequestPayload == "" || common.UnmarshalJsonStr(string(audit.RequestPayload), &payload) != nil {
		return ""
	}
	return auditQuestionText(payload, audit.RoutePath, true)
}

func auditQuestionText(payload map[string]any, path string, stored bool) string {
	if payload["body_truncated"] == true || strings.Contains(path, "/audio/") {
		return ""
	}
	switch payload["body_kind"] {
	case "websocket":
		// Each recorder owns a single response.create. Later control frames
		// and previous_response_id never supply input for this turn.
		frames, _ := payload["frames"].([]any)
		for _, entry := range frames {
			frame, _ := entry.(map[string]any)
			event := auditQuestionBody(frame["body"], frame["text"], stored)
			if event["type"] != "response.create" {
				continue
			}
			if wrapped, exists := event["response"]; exists {
				event, _ = wrapped.(map[string]any)
			}
			return auditResponsesQuestion(event["input"])
		}
		return ""
	case "form", "multipart":
		if stored && payload["body_kind"] == "form" {
			if raw, ok := payload["body_text"].(string); ok {
				values, err := url.ParseQuery(raw)
				if err != nil {
					return ""
				}
				return strings.TrimSpace(values.Get("prompt"))
			}
		}
		switch form := payload["body_form"].(type) {
		case url.Values:
			return strings.TrimSpace(form.Get("prompt"))
		case map[string][]string:
			return strings.TrimSpace(url.Values(form).Get("prompt"))
		case map[string]any:
			if values, ok := form["prompt"].([]any); ok && len(values) > 0 {
				return auditPromptText(values[0])
			}
			return auditPromptText(form["prompt"])
		}
		return ""
	}

	body := auditQuestionBody(payload["body_json"], payload["body_text"], stored)
	// Other APIs (including embeddings) also have an input field.
	path = strings.TrimSuffix(path, "/")
	if input, ok := body["input"]; ok && (path == "" || strings.HasSuffix(path, "/responses") || strings.HasSuffix(path, "/responses/compact")) {
		return auditResponsesQuestion(input)
	}
	if messages, ok := body["messages"].([]any); ok {
		return auditUserMessage(messages, false)
	}
	if contents, ok := body["contents"].([]any); ok {
		return auditUserMessage(contents, true)
	}
	return auditPromptText(body["prompt"])
}

func auditQuestionBody(decoded, raw any, stored bool) map[string]any {
	body, _ := decoded.(map[string]any)
	if text, ok := raw.(string); ok && (stored || body == nil) {
		var original map[string]any
		if common.UnmarshalJsonStr(text, &original) != nil {
			return nil
		}
		return original
	}
	return body
}

func auditPromptText(prompt any) string {
	if text, ok := prompt.(string); ok {
		return strings.TrimSpace(text)
	}
	values, _ := prompt.([]any)
	var parts []string
	for _, value := range values {
		if text, ok := value.(string); ok && strings.TrimSpace(text) != "" {
			parts = append(parts, text)
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n"))
}

func auditResponsesQuestion(input any) string {
	if text, ok := input.(string); ok {
		return auditUserText(text)
	}
	items, _ := input.([]any)
	return auditUserMessage(items, false)
}

// Only the final input item can be a new user turn. Searching backwards past
// a tool result, an image or an assistant message would repeat an old question.
func auditUserMessage(items []any, gemini bool) string {
	if len(items) == 0 {
		return ""
	}
	message, _ := items[len(items)-1].(map[string]any)
	role := message["role"]
	if role != "user" && !(gemini && role == nil) {
		return ""
	}
	content := message["content"]
	if gemini {
		content = message["parts"]
	} else if kind := message["type"]; kind != nil && kind != "message" {
		return ""
	}
	if text, ok := content.(string); ok {
		return auditUserText(text)
	}
	blocks, _ := content.([]any)
	var parts []string
	for _, block := range blocks {
		part, _ := block.(map[string]any)
		if gemini {
			if part["thought"] == true {
				continue
			}
		} else if part["type"] != "text" && part["type"] != "input_text" {
			continue
		}
		text, _ := part["text"].(string)
		if text = auditUserText(text); text != "" {
			parts = append(parts, text)
		}
	}
	return strings.Join(parts, "\n")
}

// Strip only recognized, leading Codex wrappers. Never search arbitrary code
// or quoted user text for context markers.
func auditUserText(text string) string {
	text = strings.TrimSpace(text)
	if strings.HasPrefix(text, "# AGENTS.md instructions for ") {
		_, rest, found := strings.Cut(text, "\n")
		rest = strings.TrimSpace(rest)
		if found && strings.HasPrefix(rest, "<INSTRUCTIONS>") {
			if _, after, ok := strings.Cut(rest, "</INSTRUCTIONS>"); ok {
				text = strings.TrimSpace(after)
			}
		}
	}
	if strings.HasPrefix(text, "<environment_context>") {
		if _, after, ok := strings.Cut(text, "</environment_context>"); ok {
			text = strings.TrimSpace(after)
		}
	}
	if strings.HasPrefix(text, "# Context from my IDE:") || strings.HasPrefix(text, "# Files pasted by the user:") {
		for _, marker := range []string{"\n## My request for Codex:", "\n## My request:"} {
			if _, after, ok := strings.Cut(text, marker); ok {
				return strings.TrimSpace(after)
			}
		}
		return ""
	}
	return text
}
