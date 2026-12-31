package model

import (
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRequestAuditQuestionUsesOnlyCurrentClientInput(t *testing.T) {
	for _, tc := range []struct {
		name, path, body, want string
	}{
		{"Responses string", "/v1/responses", `{"input":"继续","instructions":"system"}`, "继续"},
		{"Responses multimodal", "/v1/responses", `{"input":[{"role":"user","content":"old"},{"role":"assistant","content":"reply"},{"role":"user","content":[{"type":"input_text","text":"看图"},{"type":"input_image","image_url":"secret"},{"type":"input_text","text":"解释"}]}]}`, "看图\n解释"},
		{"tool continuation", "/v1/responses", `{"input":[{"role":"user","content":"old"},{"type":"function_call_output","output":"not a question"}]}`, ""},
		{"new request after tool", "/v1/responses", `{"previous_response_id":"old","input":[{"type":"custom_tool_call_output","output":"result"},{"role":"user","content":"新的任务"}]}`, "新的任务"},
		{"Codex context", "/v1/responses", `{"input":[{"role":"user","content":[{"type":"input_text","text":"# AGENTS.md instructions for repo\n<INSTRUCTIONS>secret</INSTRUCTIONS>\n<environment_context>env</environment_context>"},{"type":"input_text","text":"# Context from my IDE:\n\n## Active file:\nfoo.go\n\n## My request for Codex:\n请修改\n  保持缩进"}]}]}`, "请修改\n  保持缩进"},
		{"context only", "/v1/responses", `{"input":[{"role":"user","content":"old"},{"role":"user","content":"<environment_context>cwd</environment_context>"}]}`, ""},
		{"pasted code preserved", "/v1/responses", `{"input":"解释这段代码\n<environment_context>test</environment_context>"}`, "解释这段代码\n<environment_context>test</environment_context>"},
		{"chat tool", "/v1/chat/completions", `{"messages":[{"role":"user","content":"old"},{"role":"tool","content":"data"}]}`, ""},
		{"chat image only", "/v1/chat/completions", `{"messages":[{"role":"user","content":"old"},{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image"}}]}]}`, ""},
		{"chat text", "/v1/chat/completions", `{"messages":[{"role":"system","content":"rules"},{"role":"user","content":"a"},{"role":"user","content":"b"}]}`, "b"},
		{"Claude tool result", "/v1/messages", `{"messages":[{"role":"user","content":[{"type":"tool_result","content":[{"type":"text","text":"result"}]}]}]}`, ""},
		{"Claude mixed", "/v1/messages", `{"messages":[{"role":"user","content":[{"type":"tool_result","content":"hidden"},{"type":"text","text":"继续"}]}]}`, "继续"},
		{"Gemini", "/v1beta/models/x:generateContent", `{"contents":[{"role":"model","parts":[{"text":"old"}]},{"role":"user","parts":[{"text":"hi"},{"thought":true,"text":"hidden"},{"inlineData":{"data":"image"}}]}]}`, "hi"},
		{"Gemini function response", "", `{"contents":[{"role":"user","parts":[{"text":"old"}]},{"role":"user","parts":[{"functionResponse":{"response":{"text":"result"}}}]}]}`, ""},
		{"Gemini implicit user", "", `{"contents":[{"parts":[{"text":"question"}]}]}`, "question"},
		{"image", "/v1/images/generations", `{"prompt":"画风景"}`, "画风景"},
		{"completion", "/v1/completions", `{"prompt":["first","second"]}`, "first\nsecond"},
		{"embedding", "/v1/embeddings", `{"input":"not a question"}`, ""},
		{"malformed", "/v1/responses", `{"input":[null,{"role":"user","content":{}}]}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var body map[string]any
			require.NoError(t, common.UnmarshalJsonStr(tc.body, &body))
			audit := RequestAudit{RoutePath: tc.path}
			payload := map[string]any{"body_kind": "json", "body_json": body, "body_text": tc.body}
			SetRequestAuditQuestionPreview(&audit, payload)
			require.NotNil(t, audit.QuestionTextPreview)
			assert.Equal(t, tc.want, *audit.QuestionTextPreview)
			raw, err := common.Marshal(payload)
			require.NoError(t, err)
			audit.RequestPayload = RequestAuditPayload(raw)
			assert.Equal(t, tc.want, audit.QuestionText())
		})
	}
}

func TestRequestAuditStoredQuestionBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, payload, want string
	}{
		{"wrapped create", `{"body_kind":"websocket","frames":[{"body":{"type":"response.create","input":"outer","response":{"input":"inner"}}},{"body":{"type":"response.cancel"}}]}`, "inner"},
		{"text-only frame", `{"body_kind":"websocket","frames":[{"text":"{\"type\":\"response.create\",\"input\":\"hello\"}"}]}`, "hello"},
		{"control only", `{"body_kind":"websocket","frames":[{"body":{"type":"response.cancel","input":"ignore"}}]}`, ""},
		{"tool continuation", `{"body_kind":"websocket","frames":[{"body":{"type":"response.create","previous_response_id":"x","input":[{"type":"custom_tool_call_output","output":"tool result"}]}}]}`, ""},
		{"raw before filtered", `{"body_kind":"json","body_json":{"input":"filtered"},"body_text":"{\"input\":\"original\"}"}`, "original"},
		{"truncated", `{"body_truncated":true,"body_json":{"input":"incomplete"}}`, ""},
		{"form", `{"body_kind":"multipart","body_form":{"prompt":["edit image"]}}`, "edit image"},
		{"unreadable", `{"body_text":"broken"`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			audit := RequestAudit{RequestPayload: RequestAuditPayload(tc.payload)}
			assert.Equal(t, tc.want, audit.QuestionText())
		})
	}
}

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

func TestResponsesWSAuditReplaysToolTurns(t *testing.T) {
	const start = `{"type":"response.output_item.added","output_index":1,"item":{"type":"custom_tool_call","name":"exec","input":""}}`
	const first = `{"type":"response.custom_tool_call_input.delta","output_index":1,"delta":"get"}`
	const second = `{"type":"response.custom_tool_call_input.delta","output_index":1,"delta":"(1)\n"}`
	const done = `{"type":"response.custom_tool_call_input.done","output_index":1,"input":"get(1)\n"}`
	const item = `{"type":"response.output_item.done","output_index":1,"item":{"type":"custom_tool_call","name":"exec","input":"get(1)\n"}}`
	const completed = `{"type":"response.completed","response":{"reasoning":{"summary":"detailed"},"output":[{"type":"reasoning","encrypted_content":"opaque"},{"type":"custom_tool_call","name":"exec","input":"get(1)\n"}]}}`
	const other = `{"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","name":"lookup","arguments":"{\"id\":1}"}}`
	const text = `{"type":"response.output_text.delta","output_index":2,"delta":"正文"}`
	for _, tc := range []struct {
		name   string
		events []string
		want   string
	}{
		{"Codex repeated snapshots", []string{start, first, second, done, item, completed}, "[exec]\nget(1)\n"},
		{"only terminal snapshot", []string{completed}, "[exec]\nget(1)\n"},
		{"only input fragments", []string{start, first, second}, "[exec]\nget(1)\n"},
		{"parallel calls in output order", []string{start, first, other, second}, "[lookup]\n{\"id\":1}\n\n[exec]\nget(1)\n"},
		{"function fragments and replacement", []string{
			`{"type":"response.function_call_arguments.delta","delta":"partial"}`,
			`{"type":"response.function_call_arguments.done","name":"lookup","arguments":"{}"}`,
		}, "[lookup]\n{}"},
		{"message wins regardless of order", []string{start, first, text, item, completed}, "正文"},
		{"flat answer wins over tools", []string{item, `{"type":"response.completed","response":{"output_text":"正文"}}`}, "正文"},
		{"no request or configuration echo", []string{
			`{"type":"response.create","input":[{"type":"custom_tool_call_output","output":"client input"}]}`,
			`{"type":"response.completed","response":{"reasoning":{"summary":"detailed"},"tools":[{"name":"exec"}],"output":[{"type":"reasoning","encrypted_content":"opaque"}]}}`,
		}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var frames []any
			for i, event := range tc.events {
				frame := map[string]any{"text": event}
				if i%2 == 0 {
					body, err := common.DecodeJsonValue(strings.NewReader(event))
					require.NoError(t, err)
					frame["body"] = body
				}
				frames = append(frames, frame)
			}
			payload := map[string]any{"body_kind": "websocket", "aggregated_text": "", "frames": frames}
			raw, err := common.Marshal(payload)
			require.NoError(t, err)
			assert.Equal(t, tc.want, ExtractAggregatedTextFromResponsePayload(string(raw)))
			assert.Equal(t, tc.want, ExtractAggregatedTextFromAuditPayload(payload))
		})
	}

	// A truncated tool call must not leave the first text part without room.
	live := NewResponsesWSAuditAnswer(9, 1)
	for _, event := range []string{start, first, second, text, item} {
		frame := ojson.Get(event, "@this")
		live.ObserveEvent(frame.Get("type").Str, frame)
	}
	got, truncated := live.Text()
	assert.Equal(t, "正文", got)
	assert.False(t, truncated)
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
	prefix := strings.Repeat("界", requestAuditTextPreviewRuneLimit-1) + " "
	require.Equal(t, prefix+"...", buildRequestAuditTextPreview(prefix+"x"))
}

func TestBuildRequestAuditAggregatedTextPreview_TruncatesByRune(t *testing.T) {
	text := strings.Repeat("回答", 200)

	preview := buildRequestAuditTextPreview(text)

	require.Equal(t, requestAuditTextPreviewRuneLimit+3, len([]rune(preview)))
	require.Equal(t, "...", string([]rune(preview)[requestAuditTextPreviewRuneLimit:]))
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
	require.LessOrEqual(t, len([]rune(preview)), requestAuditTextPreviewRuneLimit+3)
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
