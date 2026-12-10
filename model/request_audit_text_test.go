package model

import (
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResponsesAuditExtractsAnswerAcrossEvents(t *testing.T) {
	const created = `data: {"type":"response.created","response":{"reasoning":{"summary":"detailed"},"output":[]}}`
	const reasoning = `data: {"type":"response.reasoning_summary_text.done","text":"Thinking"}`
	const first = `event: response.output_text.delta
data: {"delta":" 正","output_index":1}`
	const second = `data: {"type":"response.output_text.delta","delta":"文\n","output_index":1}`
	const done = `data: {"type":"response.output_text.done","text":" 正文！\n","output_index":1}`
	const other = `data: {"type":"response.output_text.delta","delta":"另一段","output_index":2}`
	const document = `{"object":"response","reasoning":{"summary":"detailed"},"output":[{"type":"reasoning","summary":[{"type":"summary_text","text":"Thinking"}]},{"type":"message","content":[{"type":"output_text","text":" 正文！\n"}]}]}`
	for _, tc := range []struct {
		name   string
		events []string
		want   string
	}{
		{"configuration only", []string{created}, ""},
		{"reasoning only", []string{created, reasoning}, "Thinking"},
		{"answer deltas after reasoning", []string{created, reasoning, first, second}, " 正文\n"},
		{"empty terminal text preserves delivered deltas", []string{created, first, second, `data: {"type":"response.output_text.done","output_index":1,"text":""}`}, " 正文\n"},
		{"snapshot replaces only its own deltas", []string{created, other, first, second, done}, " 正文！\n\n\n另一段"},
		{"completed response with reasoning and message", []string{created, first, done, `data: {"type":"response.completed","response":` + document + `}`}, " 正文！\n"},
		{"terminal snapshot retains another part delivered only as deltas", []string{first, other, `data: {"type":"response.completed","response":` + document + `}`}, " 正文！\n\n\n另一段"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := map[string]any{"body_kind": "event_stream", "body_text": strings.Join(tc.events, "\n\n")}
			assert.Equal(t, tc.want, ExtractAggregatedTextFromAuditPayload(payload))
		})
	}
	payload := map[string]any{"body_kind": "json", "body_text": document}
	assert.Equal(t, " 正文！\n", ExtractAggregatedTextFromAuditPayload(payload))
}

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

	preview := extractRequestAuditAggregatedTextPreview(string(rawPayload), "")

	require.Equal(t, "stored answer preview", preview)
}

func TestLegacyPreviewSurvivesTruncatedResponseWithoutRecoverableText(t *testing.T) {
	const preview = "detailed\n\nPreviously captured answer"
	const raw = `{"body_kind":"event_stream","body_truncated":true,"body_text":"data: {\"type\":\"response.output_text.delta\",\"delta\":"}`
	assert.Equal(t, preview, extractRequestAuditAggregatedTextPreview(raw, preview))
}
