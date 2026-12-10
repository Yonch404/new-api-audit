package model

import (
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/require"
)

func TestExtractAggregatedTextFromResponsePayload_PrefersCompletedEventContent(t *testing.T) {
	bodyText := strings.Join([]string{
		"event: response.created",
		`data: {"response":{"instructions":"request-side prompt","tools":[{"name":"apply_patch","description":"tool schema"}],"output":[]}}`,
		"",
		"event: response.custom_tool_call_input.delta",
		`data: {"delta":"*** Begin Patch\n"}`,
		"",
		"event: response.custom_tool_call_input.done",
		`data: {"input":"*** Begin Patch\n*** Update File: demo.txt\n*** End Patch\n"}`,
		"",
		"event: response.output_item.done",
		`data: {"item":{"type":"custom_tool_call","name":"apply_patch","input":"*** Begin Patch\n*** Update File: demo.txt\n*** End Patch\n"}}`,
	}, "\n")

	rawPayload, err := common.Marshal(map[string]any{
		"body_kind": "event_stream",
		"body_text": bodyText,
	})
	require.NoError(t, err)

	aggregated := ExtractAggregatedTextFromResponsePayload(string(rawPayload))
	require.Equal(t, "*** Begin Patch\n*** Update File: demo.txt\n*** End Patch\n", aggregated)
}

func TestExtractAggregatedTextFromResponsePayload_FallsBackToDeltaFragments(t *testing.T) {
	bodyText := strings.Join([]string{
		"event: response.output_text.delta",
		`data: {"delta":"Hel"}`,
		"",
		"event: response.output_text.delta",
		`data: {"delta":"lo"}`,
	}, "\n")

	rawPayload, err := common.Marshal(map[string]any{
		"body_kind": "event_stream",
		"body_text": bodyText,
	})
	require.NoError(t, err)

	aggregated := ExtractAggregatedTextFromResponsePayload(string(rawPayload))
	require.Equal(t, "Hello", aggregated)
}

func TestExtractAggregatedTextFromResponsePayload_DoesNotInsertExtraChunkNewlines(t *testing.T) {
	bodyText := strings.Join([]string{
		`data: {"id":"resp_x","choices":[{"delta":{"content":"Hello"}}]}`,
		"",
		`data: {"id":"resp_x","choices":[{"delta":{"content":", I"}}]}`,
		"",
		`data: {"id":"resp_x","choices":[{"delta":{"content":" am"}}]}`,
		"",
		`data: {"id":"resp_x","choices":[{"delta":{"content":" Cod"}}]}`,
		"",
		`data: {"id":"resp_x","choices":[{"delta":{"content":"ex"}}]}`,
		"",
		`data: {"id":"resp_x","choices":[{"delta":{"content":".\\n\\n"}}]}`,
		"",
		`data: {"id":"resp_x","choices":[{"delta":{"content":"- Model"}}]}`,
	}, "\n")

	rawPayload, err := common.Marshal(map[string]any{
		"body_kind": "event_stream",
		"body_text": bodyText,
	})
	require.NoError(t, err)

	aggregated := ExtractAggregatedTextFromResponsePayload(string(rawPayload))
	require.Equal(t, `Hello, I am Codex.\n\n- Model`, aggregated)
}

func TestExtractAggregatedTextFromResponsePayload_RecomputesOverBrokenStoredValue(t *testing.T) {
	bodyText := strings.Join([]string{
		`data: {"id":"resp_x","choices":[{"delta":{"content":"Hello"}}]}`,
		"",
		`data: {"id":"resp_x","choices":[{"delta":{"content":" world"}}]}`,
	}, "\n")

	rawPayload, err := common.Marshal(map[string]any{
		"aggregated_text": "H\n\ne\n\nl\n\nl\n\no",
		"body_kind":       "event_stream",
		"body_text":       bodyText,
	})
	require.NoError(t, err)

	aggregated := ExtractAggregatedTextFromResponsePayload(string(rawPayload))
	require.Equal(t, "Hello world", aggregated)
}

func TestExtractAggregatedTextFromAuditPayload_FallsBackToStructuredJSONContent(t *testing.T) {
	aggregated := ExtractAggregatedTextFromAuditPayload(map[string]any{
		"body_kind": "json",
		"body_json": map[string]any{
			"item": map[string]any{
				"type":  "custom_tool_call",
				"name":  "apply_patch",
				"input": "*** Begin Patch\n*** Add File: demo.txt\n*** End Patch\n",
			},
		},
	})

	require.Equal(t, "*** Begin Patch\n*** Add File: demo.txt\n*** End Patch\n", aggregated)
}

func TestAuditAnswerAndPreviewPreserveOutputText(t *testing.T) {
	const answer = "  {\"text\":\"literal\\n\"}\n\t"
	document, err := common.Marshal(map[string]any{"output_text": answer})
	require.NoError(t, err)
	for _, payload := range []map[string]any{
		{"body_kind": "json", "body_text": string(document), "body_json": map[string]any{"output_text": "old projection"}},
		{"body_kind": "text", "body_text": answer},
		{"body_kind": "event_stream", "body_text": "data: " + string(document) + "\n\n"},
		{"body_kind": "json", "body_json": map[string]any{"output_text": answer}},
	} {
		require.Equal(t, answer, ExtractAggregatedTextFromAuditPayload(payload))
		AttachRequestAuditAggregatedTextPreview(payload)
		require.Equal(t, answer, payload[RequestAuditAggregatedTextPreviewKey])
	}
	// The last character within the preview budget may itself be whitespace.
	prefix := strings.Repeat("界", requestAuditAggregatedTextPreviewRuneLimit-1) + " "
	require.Equal(t, prefix+"...", buildRequestAuditAggregatedTextPreview(prefix+"x"))
}

func TestBuildRequestAuditAggregatedTextPreview_TruncatesByRune(t *testing.T) {
	text := strings.Repeat("回答", 200)

	preview := buildRequestAuditAggregatedTextPreview(text)

	require.Equal(t, requestAuditAggregatedTextPreviewRuneLimit+3, len([]rune(preview)))
	require.Equal(t, "...", string([]rune(preview)[requestAuditAggregatedTextPreviewRuneLimit:]))
}

func TestAttachRequestAuditAggregatedTextPreviewStoresBoundedText(t *testing.T) {
	payload := map[string]any{
		"body_kind": "json",
		"body_json": map[string]any{
			"choices": []any{
				map[string]any{
					"message": map[string]any{
						"content": strings.Repeat("answer", 100),
					},
				},
			},
		},
	}

	AttachRequestAuditAggregatedTextPreview(payload)

	preview, ok := payload[RequestAuditAggregatedTextPreviewKey].(string)
	require.True(t, ok)
	require.LessOrEqual(t, len([]rune(preview)), requestAuditAggregatedTextPreviewRuneLimit+3)
}

func TestSetRequestAuditAggregatedTextPreviewDistinguishesEmptyNewRecord(t *testing.T) {
	audit := &RequestAudit{}
	payload := map[string]any{"body_kind": "empty"}

	SetRequestAuditAggregatedTextPreview(audit, payload)

	require.NotNil(t, audit.AggregatedTextPreview)
	require.Empty(t, *audit.AggregatedTextPreview)
	require.NotContains(t, payload, RequestAuditAggregatedTextPreviewKey)
}

func TestSetRequestAuditAggregatedTextPreviewFromStoredPayloadSupportsLegacyRecord(t *testing.T) {
	audit := &RequestAudit{
		ResponsePayload: RequestAuditPayload(`{
			"body_kind":"json",
			"body_json":{"choices":[{"message":{"content":"legacy answer"}}]}
		}`),
	}

	SetRequestAuditAggregatedTextPreviewFromStoredPayload(audit)

	require.NotNil(t, audit.AggregatedTextPreview)
	require.Equal(t, "legacy answer", *audit.AggregatedTextPreview)
}

func TestExtractRequestAuditAggregatedTextPreview_PrefersStoredPreview(t *testing.T) {
	rawPayload, err := common.Marshal(map[string]any{
		RequestAuditAggregatedTextPreviewKey: "stored answer preview",
		"body_kind":                          "event_stream",
		"body_text":                          "data: invalid-json",
	})
	require.NoError(t, err)

	preview := extractRequestAuditAggregatedTextPreview(string(rawPayload))

	require.Equal(t, "stored answer preview", preview)
}
