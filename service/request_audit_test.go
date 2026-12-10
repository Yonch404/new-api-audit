package service

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGetRequestAuditStateInitializesNilInternals(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(nil)
	c.Set(requestAuditContextKey, &requestAuditState{})

	state := GetRequestAuditState(c)
	require.NotNil(t, state)
	require.NotNil(t, state.Audit)
	require.NotNil(t, state.RequestPayload)
	require.NotNil(t, state.UpstreamRequestPayload)
	require.NotNil(t, state.UpstreamResponsePayload)
	require.NotNil(t, state.ResponsePayload)
	require.NotNil(t, state.TracePayload)
}

func TestCaptureRequestAuditUpstreamRequestStoresFinalWireBody(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(nil)
	c.Set(requestAuditContextKey, &requestAuditState{Audit: &model.RequestAudit{ModelName: "A"}})
	req, err := http.NewRequest(http.MethodPost, "https://upstream.example/v1/responses", bytes.NewReader([]byte(`{"model":"C","reasoning":{"effort":"max"}}`)))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer fixture-token")
	req.Header.Add("X-Value", "first")
	req.Header.Add("X-Value", "second")

	CaptureRequestAuditUpstreamRequest(c, req)

	state := GetRequestAuditState(c)
	require.Equal(t, "C", state.Audit.UpstreamModelName)
	require.Equal(t, "json", state.UpstreamRequestPayload["body_kind"])
	bodyJSON, ok := state.UpstreamRequestPayload["body_json"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "C", bodyJSON["model"])
	headers, ok := state.UpstreamRequestPayload["headers"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "Bearer fixture-token", headers["Authorization"])
	require.Equal(t, []string{"first", "second"}, headers["X-Value"])
}

func TestRequestAuditUpstreamBodySizeWithUnknownContentLength(t *testing.T) {
	const body = "chunked data"
	for _, tc := range []struct {
		name, contentType string
		limit             int
		wantSize          int64
	}{
		{"complete text", "text/plain", len(body), int64(len(body))},
		{"truncated text", "text/plain", 4, -1},
		{"streamed binary", "application/octet-stream", 4, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("REQUEST_AUDIT_MAX_TEXT_BYTES", strconv.Itoa(tc.limit))
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			state := ensureRequestAuditState(&requestAuditState{})
			c.Set(requestAuditContextKey, state)
			req, err := http.NewRequest(http.MethodPost, "https://upstream.example", io.NopCloser(strings.NewReader(body)))
			require.NoError(t, err)
			req.Header.Set("Content-Type", tc.contentType)
			req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(body)), nil }
			CaptureRequestAuditUpstreamRequest(c, req)

			if tc.contentType == "application/octet-stream" {
				assert.Equal(t, tc.wantSize, state.UpstreamRequestPayload["body_meta"].(map[string]any)["size"])
			} else {
				assert.Equal(t, tc.wantSize, state.UpstreamRequestPayload["body_size"])
				assert.Equal(t, body[:tc.limit], state.UpstreamRequestPayload["body_text"])
			}
		})
	}
}

func TestCaptureRequestAuditUpstreamResponseKeepsRawPayloadBeforeClientRewrite(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(nil)
	state := &requestAuditState{Audit: &model.RequestAudit{}}
	c.Set(requestAuditContextKey, state)
	resp := &http.Response{
		StatusCode:    http.StatusOK,
		Status:        "200 OK",
		Header:        http.Header{"Content-Type": []string{"application/json"}},
		Body:          io.NopCloser(bytes.NewReader([]byte(`{"model":"upstream-model"}`))),
		ContentLength: int64(len(`{"model":"upstream-model"}`)),
	}

	CaptureRequestAuditUpstreamResponse(c, resp)
	readBody, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, `{"model":"upstream-model"}`, string(readBody))
	finalizeRequestAuditUpstreamResponse(GetRequestAuditState(c))

	bodyJSON, ok := GetRequestAuditState(c).UpstreamResponsePayload["body_json"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "upstream-model", bodyJSON["model"])
}

func TestCaptureRequestAuditRelayInfoWithMinimalStateDoesNotPanic(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(nil)
	c.Set(requestAuditContextKey, &requestAuditState{
		Audit: &model.RequestAudit{},
	})

	require.NotPanics(t, func() {
		CaptureRequestAuditRelayInfo(c, &relaycommon.RelayInfo{
			RelayFormat:     types.RelayFormatOpenAI,
			OriginModelName: "deepseek-chat",
			ChannelMeta: &relaycommon.ChannelMeta{
				UpstreamModelName: "deepseek-chat",
			},
		})
	})

	state := GetRequestAuditState(c)
	require.Equal(t, "deepseek-chat", state.Audit.UpstreamModelName)
	require.Equal(t, "deepseek-chat", state.Audit.ModelName)
}

func TestCaptureRequestAuditRelayInfoWithoutChannelMetaDoesNotPanic(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(nil)
	c.Set(requestAuditContextKey, &requestAuditState{
		Audit: &model.RequestAudit{},
	})

	require.NotPanics(t, func() {
		CaptureRequestAuditRelayInfo(c, &relaycommon.RelayInfo{
			RelayFormat:     types.RelayFormatOpenAI,
			OriginModelName: "deepseek-chat",
		})
	})

	state := GetRequestAuditState(c)
	require.Equal(t, "", state.Audit.UpstreamModelName)
	require.Equal(t, "deepseek-chat", state.Audit.ModelName)
}

func TestCaptureRequestAuditRelayInfoKeepsWirePayloadsSerializable(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(nil)
	c.Set(requestAuditContextKey, &requestAuditState{Audit: &model.RequestAudit{}})

	info := &relaycommon.RelayInfo{
		RelayFormat:     types.RelayFormatOpenAI,
		OriginModelName: "client-model",
	}
	info.PriceData.AddOtherRatio("duration", 2)
	CaptureRequestAuditRelayInfo(c, info)

	state := GetRequestAuditState(c)
	state.TracePayload["upstream_request"] = map[string]any{
		"body_json": map[string]any{"model": "upstream-model"},
	}
	state.TracePayload["upstream_response"] = map[string]any{
		"body_json": map[string]any{"model": "upstream-model"},
	}

	raw := marshalAuditPart(state.TracePayload)
	require.NotEmpty(t, raw)

	var trace map[string]any
	require.NoError(t, common.Unmarshal([]byte(raw), &trace))
	require.Contains(t, trace, "upstream_request")
	require.Contains(t, trace, "upstream_response")
	billing, ok := trace["billing"].(map[string]any)
	require.True(t, ok)
	otherRatios, ok := billing["other_ratios"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, float64(2), otherRatios["duration"])
}

func TestSyncRequestAuditRelayInfoCapturesMappedModel(t *testing.T) {
	state := &requestAuditState{
		Audit: &model.RequestAudit{
			ModelName: "alias-model",
		},
		ResponsePayload: map[string]any{},
		TracePayload:    map[string]any{},
		RelayInfo: &relaycommon.RelayInfo{
			OriginModelName: "alias-model",
			ChannelMeta: &relaycommon.ChannelMeta{
				UpstreamModelName: "real-upstream-model",
				IsModelMapped:     true,
			},
		},
	}

	syncRequestAuditRelayInfo(state)

	require.Equal(t, "real-upstream-model", state.Audit.UpstreamModelName)
	modelResolution, ok := state.TracePayload["model_resolution"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "alias-model", modelResolution["requested_model"])
	require.Equal(t, "real-upstream-model", modelResolution["upstream_model"])
	require.Equal(t, true, modelResolution["is_model_mapped"])
}

func TestSyncRequestAuditRelayInfoFallsBackToLinkedLogMapping(t *testing.T) {
	state := &requestAuditState{
		Audit: &model.RequestAudit{
			ModelName: "dsr",
		},
		ResponsePayload: map[string]any{},
		TracePayload:    map[string]any{},
		RelayInfo: &relaycommon.RelayInfo{
			OriginModelName: "dsr",
		},
	}

	applyRequestAuditMetadataFromLinkedLog(state, &model.Log{
		ModelName: "dsr",
	}, map[string]any{
		"upstream_model_name": "deepseek-reasoner",
		"is_model_mapped":     true,
	})
	syncRequestAuditRelayInfo(state)

	require.Equal(t, "deepseek-reasoner", state.Audit.UpstreamModelName)
	modelResolution, ok := state.TracePayload["model_resolution"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "dsr", modelResolution["requested_model"])
	require.Equal(t, "deepseek-reasoner", modelResolution["upstream_model"])
	require.Equal(t, true, modelResolution["is_model_mapped"])
}

func TestResponsesWSAuditPreservesAllJSONFieldsAndMarksBinaryFrames(t *testing.T) {
	a := &ResponsesWSAudit{requestAuditState: ensureRequestAuditState(&requestAuditState{}), byteLimit: 4096, answer: model.NewResponsesAuditAnswer(4096, maxWSAuditFrames)}
	text := strings.Repeat("identifier", 30)
	for _, event := range []map[string]any{
		{"type": "response.output_text.delta", "delta": text},
		{"type": "response.output_audio.delta", "delta": "AAAA"},
		{"type": "response.output_item.done", "item": map[string]any{"type": "image_generation_call", "result": "BBBB"}},
	} {
		body, err := common.Marshal(event)
		require.NoError(t, err)
		a.Frame(AuditClientResponse, websocket.TextMessage, body)
	}
	a.Frame(AuditClientResponse, websocket.BinaryMessage, []byte("binary-content"))
	stored, err := common.Marshal(a.ResponsePayload)
	require.NoError(t, err)
	assert.Contains(t, string(stored), text)
	assert.Contains(t, string(stored), "AAAA")
	assert.Contains(t, string(stored), "BBBB")
	assert.NotContains(t, string(stored), "binary-content")
	assert.Equal(t, 4, a.ResponsePayload["frame_count"])
}

func TestRequestAuditKeepsOriginalHTTPBodiesInAllFourDirections(t *testing.T) {
	const secret = "audit-test-token"
	for _, tc := range []struct {
		name, contentType, body, field string
	}{
		{"JSON", "application/json", `{"model":"visible","item_id":9007199254740993,"image_url":"https://files.example/image.png?sig=audit-test-token","tools":[{"type":"mcp","server_url":"https://user:audit-test-token@mcp.example/tools?sig=audit-test-token","headers":{"X-Custom":"audit-test-token"}}],"api_key":"audit-test-token"}`, "body_json"},
		{"form", "application/x-www-form-urlencoded", "model=visible&access_token=audit-test-token", "body_form"},
		{"SSE", "text/event-stream", "event: completion\r\ndata: {\"choices\":[{\"delta\":{\"content\":\"visible\"}}],\r\ndata: \"client_secret\":\"audit-test-token\"}\r\n\r\ndata: [DONE]\r\n\r\n", "body_text"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(tc.body))
			c.Request.Header.Set("Content-Type", tc.contentType)
			state := ensureRequestAuditState(&requestAuditState{})
			c.Set(requestAuditContextKey, state)
			captureRequestAuditRequest(c, state)
			t.Cleanup(func() { common.CleanupBodyStorage(c) })
			wire, err := io.ReadAll(c.Request.Body)
			require.NoError(t, err)
			assert.Equal(t, tc.body, string(wire))

			const upstreamURL = "https://fixture:audit-test-token@upstream.example/responses?sig=audit-test-token&x=%2f"
			up, err := http.NewRequest(http.MethodPost, upstreamURL, strings.NewReader(tc.body))
			require.NoError(t, err)
			up.Header.Set("Content-Type", tc.contentType)
			CaptureRequestAuditUpstreamRequest(c, up)
			assert.Equal(t, upstreamURL, state.UpstreamRequestPayload["url"])
			resp := &http.Response{Header: up.Header.Clone(), Body: io.NopCloser(strings.NewReader(tc.body))}
			resp.Header.Add("Set-Cookie", "session=raw-one")
			resp.Header.Add("Set-Cookie", "other=raw-two")
			CaptureRequestAuditUpstreamResponse(c, resp)
			_, err = io.Copy(io.Discard, resp.Body)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			finalizeRequestAuditUpstreamResponse(state)
			assert.Equal(t, []string{"session=raw-one", "other=raw-two"}, state.UpstreamResponsePayload["headers"].(map[string]any)["Set-Cookie"])
			c.Writer.Header().Set("Content-Type", tc.contentType)
			state.Writer = &auditResponseWriter{ResponseWriter: c.Writer, maxBytes: 4096}
			_, err = state.Writer.WriteString(tc.body)
			require.NoError(t, err)
			captureRequestAuditResponse(c, state)
			for _, payload := range []map[string]any{state.RequestPayload, state.ResponsePayload, state.UpstreamRequestPayload, state.UpstreamResponsePayload} {
				assert.Contains(t, payload, tc.field)
				raw := marshalAuditPart(payload)
				assert.Contains(t, raw, "visible")
				assert.Contains(t, raw, secret)
				assert.Equal(t, tc.body, payload["body_text"])
				if tc.name == "JSON" {
					assert.Contains(t, raw, "9007199254740993")
					assert.Contains(t, raw, "https://user:audit-test-token@mcp.example/tools?sig=audit-test-token")
				}
			}
			if tc.name == "SSE" {
				assert.Equal(t, "visible", model.ExtractAggregatedTextFromAuditPayload(state.ResponsePayload))
				assert.Contains(t, state.ResponsePayload["body_text"], "[DONE]")
			}
		})
	}
}

func TestRequestAuditTruncatedStructuredBodyKeepsCapturedPrefix(t *testing.T) {
	t.Setenv("REQUEST_AUDIT_MAX_TEXT_BYTES", "34")
	const raw = `{"api_key":"private-secret","input":"long enough to be truncated"}`
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(raw))
	c.Request.Header.Set("Content-Type", "application/json")
	state := ensureRequestAuditState(&requestAuditState{})
	captureRequestAuditRequest(c, state)
	t.Cleanup(func() { common.CleanupBodyStorage(c) })
	assert.Equal(t, true, state.RequestPayload["body_truncated"])
	assert.Equal(t, int64(len(raw)), state.RequestPayload["body_size"])
	assert.Equal(t, raw[:34], state.RequestPayload["body_text"])
	assert.NotContains(t, state.RequestPayload, "body_json")
	replayed, err := io.ReadAll(c.Request.Body)
	require.NoError(t, err)
	assert.Equal(t, raw, string(replayed))
}

func TestRequestAuditRetryCountExcludesInitialAttempt(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	state := ensureRequestAuditState(&requestAuditState{})
	c.Set(requestAuditContextKey, state)
	AppendRequestAuditAttempt(c, 1, "first", 1, 0, io.ErrUnexpectedEOF)
	assert.Zero(t, state.Audit.RetryCount)
	var success *types.NewAPIError
	AppendRequestAuditAttempt(c, 2, "second", 1, 1, success)
	assert.Equal(t, 1, state.Audit.RetryCount)
	attempts := state.TracePayload["attempts"].([]map[string]any)
	require.Len(t, attempts, 2)
	assert.NotContains(t, attempts[1], "error")
}

func TestHTTPAuditKeepsPartialUpstreamBodyAndOriginalReadFailure(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	state := ensureRequestAuditState(&requestAuditState{})
	c.Set(requestAuditContextKey, state)
	req := httptest.NewRequest(http.MethodGet, "/first", nil)
	CaptureRequestAuditUpstreamRequest(c, req)
	resp := &http.Response{
		StatusCode: http.StatusServiceUnavailable,
		Body: io.NopCloser(io.MultiReader(
			strings.NewReader("partial message"), iotest.ErrReader(io.ErrUnexpectedEOF),
		)),
	}
	CaptureRequestAuditUpstreamResponse(c, resp)
	handlerErr := RelayErrorHandler(t.Context(), resp, false)
	require.NoError(t, resp.Body.Close())
	AppendRequestAuditAttempt(c, 1, "first", 1, 0, handlerErr)
	CaptureRequestAuditUpstreamRequest(c, httptest.NewRequest(http.MethodGet, "/next", nil))

	attempts := state.TracePayload["attempts"].([]map[string]any)
	require.Len(t, attempts, 1)
	assert.Equal(t, io.ErrUnexpectedEOF.Error(), attempts[0]["error"])
	recorded := attempts[0]["upstream_response"].(map[string]any)
	assert.Equal(t, "partial message", recorded["body_text"])
	assert.Equal(t, http.StatusServiceUnavailable, recorded["status_code"])
}

func TestHTTPAuditDoesNotReportLocalStreamShutdownAsUpstreamFailure(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	state := ensureRequestAuditState(&requestAuditState{})
	c.Set(requestAuditContextKey, state)
	CaptureRequestAuditUpstreamRequest(c, httptest.NewRequest(http.MethodGet, "/stream", nil))
	reader, writer := io.Pipe()
	defer writer.Close()
	resp := &http.Response{StatusCode: http.StatusOK, Body: reader}
	CaptureRequestAuditUpstreamResponse(c, resp)
	done := make(chan error, 1)
	go func() {
		_, err := io.Copy(io.Discard, resp.Body)
		done <- err
	}()
	_, err := io.WriteString(writer, "delivered")
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.ErrorIs(t, <-done, io.ErrClosedPipe)

	AppendRequestAuditAttempt(c, 1, "stream", 1, 0, nil)
	finalizeRequestAuditUpstreamResponse(state)
	attempts := state.TracePayload["attempts"].([]map[string]any)
	require.Len(t, attempts, 1)
	assert.NotContains(t, attempts[0], "error")
	assert.NotContains(t, state.UpstreamResponsePayload, "transport_error")
	assert.Equal(t, "delivered", state.UpstreamResponsePayload["body_text"])
}

func TestRequestAuditSSEPreservesWireSyntaxUpToByteLimit(t *testing.T) {
	const first = ": ignored by preview\r\nevent: sample\r\ndata: 一\r\ndata: two\r\n\r\n"
	const raw = first + "data:{\"token\":0}\n\n"
	start := strings.Index(raw, "一")
	for _, tc := range []struct{ limit, prefix int }{
		{len(raw), len(raw)}, {len(first) + 7, len(first) + 7}, {start + 2, start},
	} {
		t.Run(strconv.Itoa(tc.limit), func(t *testing.T) {
			t.Setenv("REQUEST_AUDIT_MAX_TEXT_BYTES", strconv.Itoa(tc.limit))
			body, truncated, err := readAuditBody(strings.NewReader(raw))
			require.NoError(t, err)
			payload := map[string]any{}
			populateAuditBody(payload, body, int64(len(raw)), truncated, "text/event-stream")
			assert.Equal(t, raw[:tc.prefix], payload["body_text"])
			assert.Equal(t, tc.limit < len(raw), payload["body_truncated"])
		})
	}
}

func TestRequestAuditMultipartSharesOneTextBudget(t *testing.T) {
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	require.NoError(t, form.WriteField("token", "visible"))
	require.NoError(t, form.WriteField("prompt", "visible"))
	file, err := form.CreateFormFile("file", "example.bin")
	require.NoError(t, err)
	_, err = io.WriteString(file, "private-file-bytes")
	require.NoError(t, err)
	require.NoError(t, form.Close())
	for _, limit := range []int{0, 16, 100} {
		t.Run(strconv.Itoa(limit), func(t *testing.T) {
			t.Setenv("REQUEST_AUDIT_MAX_TEXT_BYTES", strconv.Itoa(limit))
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/files", bytes.NewReader(body.Bytes()))
			c.Request.Header.Set("Content-Type", form.FormDataContentType())
			state := ensureRequestAuditState(&requestAuditState{})
			captureRequestAuditRequest(c, state)
			t.Cleanup(func() { common.CleanupBodyStorage(c) })
			stored := marshalAuditPart(state.RequestPayload)
			assert.Contains(t, stored, "example.bin")
			assert.NotContains(t, stored, "private-file-bytes")
			assert.Equal(t, limit < 25, state.RequestPayload["body_truncated"])
			assert.Equal(t, limit >= 25, strings.Contains(stored, "visible"))
		})
	}
}

type partialAuditResponseWriter struct{ http.ResponseWriter }

func (w partialAuditResponseWriter) Write(data []byte) (int, error) {
	n, _ := w.ResponseWriter.Write(data[:2])
	return n, io.ErrClosedPipe
}

func TestRequestAuditCapturesOnlyDeliveredHTTPBytes(t *testing.T) {
	c, _ := gin.CreateTestContext(partialAuditResponseWriter{httptest.NewRecorder()})
	c.Writer.Header().Set("Content-Type", "text/plain")
	state := ensureRequestAuditState(&requestAuditState{})
	state.Audit.Success = true
	state.Writer = &auditResponseWriter{ResponseWriter: c.Writer, maxBytes: 1024}
	n, err := state.Writer.WriteString("ok-undelivered")
	require.ErrorIs(t, err, io.ErrClosedPipe)
	assert.Equal(t, 2, n)
	captureRequestAuditResponse(c, state)
	assert.Equal(t, "ok", state.ResponsePayload["body_text"])
	assert.Equal(t, int64(2), state.ResponsePayload["body_size"])
	assert.Equal(t, true, state.TracePayload["client_write_failed"])
	assert.False(t, state.Audit.Success)
}
