package model

import (
	"strings"

	"github.com/MoeForge/moego/ojson"
	"github.com/QuantumNous/new-api/common"
)

type auditTextMode int

const (
	auditTextModeSnapshot auditTextMode = iota
	auditTextModeFragment
)

var auditTextSnapshotContainerKeys = []string{
	"choices",
	"choice",
	"candidate",
	"candidates",
	"message",
	"content",
	"contents",
	"part",
	"parts",
	"output",
	"outputs",
	"item",
	"items",
	"response",
	"responses",
	"result",
	"results",
	"error",
	"errors",
	"data",
	"tool_call",
	"tool_calls",
	"function_call",
	"function_calls",
	"call",
	"calls",
	"chunk",
	"chunks",
	"segment",
	"segments",
	"block",
	"blocks",
}

var auditTextFragmentContainerKeys = []string{
	"choices",
	"choice",
	"candidate",
	"candidates",
	"message",
	"content",
	"contents",
	"part",
	"parts",
	"output",
	"outputs",
	"item",
	"items",
	"response",
	"responses",
	"result",
	"results",
	"error",
	"errors",
	"data",
	"delta",
	"deltas",
	"tool_call",
	"tool_calls",
	"function_call",
	"function_calls",
	"call",
	"calls",
	"chunk",
	"chunks",
	"segment",
	"segments",
	"block",
	"blocks",
}

var auditTextPrimaryKeys = []string{
	"aggregated_text",
	"output_text",
	"text",
	"reasoning_content",
	"reasoning",
	"summary",
	"transcript",
	"code",
	"value",
	"description",
}

var auditTextFallbackKeys = []string{
	"arguments",
	"argument",
	"input",
}

var auditTextIgnoredKeys = map[string]struct{}{
	"body_kind":         {},
	"body_text":         {},
	"body_json":         {},
	"headers":           {},
	"header":            {},
	"id":                {},
	"ids":               {},
	"object":            {},
	"type":              {},
	"status":            {},
	"role":              {},
	"event":             {},
	"index":             {},
	"indices":           {},
	"sequence_number":   {},
	"output_index":      {},
	"item_id":           {},
	"call_id":           {},
	"created_at":        {},
	"completed_at":      {},
	"encrypted_content": {},
	"obfuscation":       {},
	"instructions":      {},
	"prompt":            {},
	"tools":             {},
	"tool_choice":       {},
	"format":            {},
	"schema":            {},
	"properties":        {},
	"parameters":        {},
	"usage":             {},
}

var auditTextFragmentKeys = map[string]struct{}{
	"delta":         {},
	"deltas":        {},
	"text_delta":    {},
	"content_delta": {},
	"partial_text":  {},
}

var auditTextDirectStringKeys = map[string]struct{}{
	"aggregated_text":   {},
	"output_text":       {},
	"text":              {},
	"reasoning_content": {},
	"reasoning":         {},
	"summary":           {},
	"transcript":        {},
	"code":              {},
	"value":             {},
	"description":       {},
	"arguments":         {},
	"argument":          {},
	"input":             {},
	"delta":             {},
	"deltas":            {},
	"message":           {},
	"content":           {},
	"contents":          {},
	"output":            {},
	"outputs":           {},
}

func ExtractAggregatedTextFromAuditPayload(payload map[string]any) string {
	if len(payload) == 0 {
		return ""
	}
	if payload["body_kind"] == "websocket" {
		// Live captures aggregate before the frame limit is applied. A raw
		// wire capture may only contain the retained frames.
		if text, _ := payload["aggregated_text"].(string); text != "" {
			return text
		}
		frames, err := common.Marshal(payload["frames"])
		if err != nil {
			return ""
		}
		return replayResponsesWSAnswer(ojson.GetBytesNoCopy(frames, "@this"))
	}
	bodyText, captured := payload["body_text"].(string)
	kind, _ := payload["body_kind"].(string)
	bodyJSON, hasJSON := payload["body_json"]
	if captured && kind == "event_stream" {
		if text := extractAuditTextFromEventStream(bodyText, auditTextModeSnapshot); text != "" {
			return text
		}
		return extractAuditTextFromEventStream(bodyText, auditTextModeFragment)
	}
	if captured {
		if kind != "json" && !hasJSON {
			return bodyText
		}
		// Some earlier records stored a filtered body_json alongside the
		// original body_text. A complete captured document takes precedence.
		if value, err := common.DecodeJsonValue(strings.NewReader(bodyText)); err == nil {
			bodyJSON, hasJSON = value, true
		}
	}
	if hasJSON {
		if text := extractRepresentativeAuditText(bodyJSON, auditTextModeSnapshot); text != "" {
			return text
		}
		return extractRepresentativeAuditText(bodyJSON, auditTextModeFragment)
	}
	text, _ := payload["aggregated_text"].(string)
	return text
}

func extractAuditTextFromEventStream(bodyText string, mode auditTextMode) string {
	bodyText = strings.ReplaceAll(bodyText, "\r\n", "\n")
	bodyText = strings.ReplaceAll(bodyText, "\r", "\n")
	var parts []string
	// The captured SSE body already bounds the number and size of text parts.
	answer := NewResponsesAuditAnswer(len(bodyText), len(bodyText))
	for event := range strings.SplitSeq(bodyText, "\n\n") {
		var data []string
		var eventType string
		for line := range strings.SplitSeq(event, "\n") {
			field, value, _ := strings.Cut(line, ":")
			switch field {
			case "data":
				data = append(data, strings.TrimPrefix(value, " "))
			case "event":
				eventType = strings.TrimSpace(value)
			}
		}
		payload := strings.Join(data, "\n")
		if payload == "" || payload == "[DONE]" {
			continue
		}
		var item any
		if common.UnmarshalJsonStr(payload, &item) != nil {
			if mode == auditTextModeFragment {
				trimmed := strings.TrimSpace(payload)
				if !strings.HasPrefix(trimmed, "{") && !strings.HasPrefix(trimmed, "[") {
					parts = append(parts, payload)
				}
			}
			continue
		}
		if obj, ok := item.(map[string]any); ok {
			if kind, _ := obj["type"].(string); kind != "" {
				eventType = kind
			}
			if strings.HasPrefix(eventType, "response.") {
				if response, ok := obj["response"].(map[string]any); ok {
					item = responsesAuditOutput(response)
					// Some compatible providers return just one flat final answer.
					// Indexed snapshots are merged with deltas from the other parts.
					output, _ := response["output"].([]any)
					if text, ok := item.(string); ok && len(output) == 0 && (eventType == "response.completed" || eventType == "response.done") {
						return text
					}
				}
				if mode == auditTextModeSnapshot {
					answer.ObserveEvent(eventType, ojson.Get(payload, "@this"))
				}
			}
		}
		if text := extractRepresentativeAuditText(item, mode); text != "" {
			parts = append(parts, text)
		}
	}
	if text, _ := answer.Text(); text != "" {
		return text
	}
	if mode == auditTextModeFragment {
		return joinAuditTextParts(parts, "", false)
	}
	return joinAuditTextParts(parts, "\n\n", true)
}

// Select the answer from a Responses document. Only actual output items and
// errors are candidates for the fallback, never the reasoning configuration.
func responsesAuditOutput(response map[string]any) any {
	output, _ := response["output"].([]any)
	var parts []string
	for _, entry := range output {
		message, _ := entry.(map[string]any)
		if message["type"] != "message" {
			continue
		}
		content, _ := message["content"].([]any)
		for _, value := range content {
			part, _ := value.(map[string]any)
			if text, _ := part["text"].(string); part["type"] == "output_text" && text != "" {
				parts = append(parts, text)
			}
		}
	}
	if len(parts) > 0 {
		return strings.Join(parts, "\n\n")
	}
	if text, _ := response["output_text"].(string); text != "" {
		return text
	}
	return map[string]any{"items": output, "error": response["error"]}
}

func extractRepresentativeAuditText(value any, mode auditTextMode) string {
	switch item := value.(type) {
	case map[string]any:
		return extractAuditTextFromMap(item, mode)
	case []any:
		parts := make([]string, 0, len(item))
		for _, subItem := range item {
			if text := extractRepresentativeAuditText(subItem, mode); text != "" {
				parts = append(parts, text)
			}
		}
		if mode == auditTextModeFragment {
			return joinAuditTextParts(parts, "", false)
		}
		return joinAuditTextParts(parts, "\n", true)
	case string:
		return item
	default:
		return ""
	}
}

func extractAuditTextFromMap(item map[string]any, mode auditTextMode) string {
	_, hasOutput := item["output"].([]any)
	if item["object"] == "response" || hasOutput {
		output := responsesAuditOutput(item)
		if text, ok := output.(string); ok {
			return text
		}
		if item["object"] == "response" || item["reasoning"] != nil {
			return extractRepresentativeAuditText(output, mode)
		}
	}
	processed := make(map[string]struct{})
	if text := collectAuditTextFromKeys(item, auditTextContainerKeysForMode(mode), mode, processed); text != "" {
		return text
	}
	if text := collectAuditTextFromKeys(item, auditTextPrimaryKeys, mode, processed); text != "" {
		return text
	}
	if text := collectAuditTextFromKeys(item, auditTextFallbackKeys, mode, processed); text != "" {
		return text
	}
	return ""
}

func collectAuditTextFromKeys(item map[string]any, keys []string, mode auditTextMode, processed map[string]struct{}) string {
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		if _, ok := processed[key]; ok {
			continue
		}
		value, exists := item[key]
		if !exists {
			continue
		}
		processed[key] = struct{}{}
		if text := extractAuditTextFromField(key, value, mode); text != "" {
			parts = append(parts, text)
		}
	}
	if mode == auditTextModeFragment {
		return joinAuditTextParts(parts, "", false)
	}
	return joinAuditTextParts(parts, "\n", true)
}

func auditTextContainerKeysForMode(mode auditTextMode) []string {
	if mode == auditTextModeFragment {
		return auditTextFragmentContainerKeys
	}
	return auditTextSnapshotContainerKeys
}

func extractAuditTextFromField(key string, value any, mode auditTextMode) string {
	normalizedKey := strings.ToLower(strings.TrimSpace(key))
	if _, ok := auditTextIgnoredKeys[normalizedKey]; ok {
		return ""
	}
	if _, ok := auditTextFragmentKeys[normalizedKey]; ok && mode != auditTextModeFragment {
		return extractAuditCompositeText(value, mode)
	}
	if _, ok := auditTextDirectStringKeys[normalizedKey]; ok {
		return extractRepresentativeAuditText(value, mode)
	}
	return extractAuditCompositeText(value, mode)
}

func extractAuditCompositeText(value any, mode auditTextMode) string {
	switch item := value.(type) {
	case map[string]any:
		return extractAuditTextFromMap(item, mode)
	case []any:
		parts := make([]string, 0, len(item))
		for _, subItem := range item {
			if text := extractRepresentativeAuditText(subItem, mode); text != "" {
				parts = append(parts, text)
			}
		}
		if mode == auditTextModeFragment {
			return joinAuditTextParts(parts, "", false)
		}
		return joinAuditTextParts(parts, "\n", true)
	default:
		return ""
	}
}

func joinAuditTextParts(parts []string, separator string, dedupe bool) string {
	if len(parts) == 0 {
		return ""
	}
	result := make([]string, 0, len(parts))
	seen := make(map[string]struct{}, len(parts))
	for _, part := range parts {
		if part == "" {
			continue
		}
		if dedupe {
			if _, ok := seen[part]; ok {
				continue
			}
			seen[part] = struct{}{}
		}
		result = append(result, part)
	}
	return strings.Join(result, separator)
}
