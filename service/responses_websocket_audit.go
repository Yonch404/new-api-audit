package service

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/MoeForge/moego/ojson"
	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
)

// A recorder belongs to one response.create worker, including its deferred
// terminal write. Readers of the shared connection never mutate it.
type ResponsesWSAudit struct {
	*requestAuditState
	byteLimit       int
	answerBytes     int
	answerParts     map[[2]int]*wsAnswerPart
	answerTruncated bool
	firstWrite      bool
}

type wsAnswerPart struct {
	strings.Builder
	truncated bool
}

type AuditFrameDirection int

const maxWSAuditFrames = 4096

const (
	AuditClientRequest AuditFrameDirection = iota
	AuditUpstreamRequest
	AuditUpstreamResponse
	AuditClientResponse
)

func BeginResponsesWSAudit(requestID, connectionID, path, eventID, streamID string, turn int) *ResponsesWSAudit {
	if !ShouldEnableRequestAudit() {
		return nil
	}
	now := time.Now()
	state := ensureRequestAuditState(&requestAuditState{Audit: &model.RequestAudit{
		RequestID: requestID, CreatedAt: now.Unix(), StartedAt: now.UnixMilli(), RouteGroup: "responses_websocket",
		RoutePath: path, Method: http.MethodGet, Mode: GetRequestAuditMode(), IsStream: true,
		RelayFormat: string(types.RelayFormatOpenAIResponses),
	}})
	state.TracePayload["turn"] = turn
	state.TracePayload["transport"] = "websocket"
	state.TracePayload["connection_request_id"] = connectionID
	if streamID != "" {
		state.TracePayload["stream_id"] = streamID
	}
	audit := &ResponsesWSAudit{requestAuditState: state, byteLimit: max(0, getRequestAuditMaxTextBytes()), answerParts: make(map[[2]int]*wsAnswerPart)}
	audit.SetReference("event_id", eventID)
	return audit
}

// SetReference limits client and provider correlation IDs independently of
// debug logging. Copy bounded slices so they cannot pin a large frame.
func (a *ResponsesWSAudit) SetReference(key, value string) {
	if a == nil || value == "" {
		return
	}
	const maxIDBytes = 256
	if len(value) > maxIDBytes {
		end := maxIDBytes
		for end > 0 && !utf8.RuneStart(value[end]) {
			end--
		}
		value = value[:end]
	}
	a.TracePayload[key] = strings.Clone(value)
}

// The inner Gin engine authenticates each create independently. Bind only
// the identity established for this turn, including on a rate-limit rejection.
type responsesWSAuditKey struct{}

func (a *ResponsesWSAudit) RequestContext(ctx context.Context) context.Context {
	if a == nil {
		return ctx
	}
	return context.WithValue(ctx, responsesWSAuditKey{}, a)
}

func BindResponsesWSAudit(c *gin.Context) {
	a, _ := c.Request.Context().Value(responsesWSAuditKey{}).(*ResponsesWSAudit)
	if a == nil {
		return
	}
	c.Set(requestAuditContextKey, a.requestAuditState)
	a.Audit.UserId = c.GetInt("id")
	a.Audit.Username = c.GetString("username")
	a.Audit.Group = c.GetString("group")
	a.Audit.TokenId = c.GetInt("token_id")
	a.Audit.TokenName = c.GetString("token_name")
}

// Capture only protocol headers. A custom upstream header or signed query can
// carry credentials even if its name does not look like a secret.
func CaptureAuditWebSocketHandshake(c *gin.Context, headers http.Header, response *http.Response) {
	state := GetRequestAuditState(c)
	if state == nil || state.Audit.RouteGroup != "responses_websocket" {
		return
	}
	handshake := map[string]any{}
	if response != nil {
		handshake["status"] = response.StatusCode
	}
	for _, key := range []string{"Content-Type", "OpenAI-Beta", "Sec-WebSocket-Version"} {
		if v := headers.Get(key); v != "" {
			handshake[key] = truncateAuditText(v)
		}
	}
	state.TracePayload["upstream_handshake"] = handshake
}

func (a *ResponsesWSAudit) Frame(direction AuditFrameDirection, kind int, data []byte) {
	if a == nil {
		return
	}
	var payload map[string]any
	switch direction {
	case AuditClientRequest:
		payload = a.RequestPayload
	case AuditUpstreamRequest:
		payload = a.UpstreamRequestPayload
	case AuditUpstreamResponse:
		payload = a.UpstreamResponsePayload
	case AuditClientResponse:
		payload = a.ResponsePayload
		if !a.firstWrite {
			a.Audit.FirstResponseMs = time.Now().UnixMilli() - a.Audit.StartedAt
			a.firstWrite = true
		}
	}
	payload["body_kind"] = "websocket"
	count, _ := payload["frame_count"].(int)
	payload["frame_count"] = count + 1
	total, _ := payload["body_size"].(int64)
	payload["body_size"] = total + int64(len(data))
	if direction == AuditClientResponse && kind == websocket.TextMessage {
		a.observeAnswer(data)
	}
	if count >= maxWSAuditFrames || total+int64(len(data)) > int64(a.byteLimit) {
		payload["truncated"] = true
		a.TracePayload["frames_truncated"] = true
		return
	}
	frame := map[string]any{"size": len(data)}
	var msg map[string]any
	if kind == websocket.TextMessage && common.Unmarshal(data, &msg) == nil && msg != nil {
		frame["body"] = sanitizeObject(msg)
	} else {
		frame["omitted"] = true
	}
	frames, _ := payload["frames"].([]any)
	payload["frames"] = append(frames, frame)
}

// Answer text has its own bound. An oversized frame can still contribute
// its visible text without retaining the rest of the frame or its backing array.
func (a *ResponsesWSAudit) observeAnswer(data []byte) {
	root := ojson.GetBytesNoCopy(data, "@this")
	if !root.IsObject() {
		return
	}
	eventType := root.Get("type").Str
	switch eventType {
	case "response.output_text.delta", "response.output_text.done":
		key := [2]int{int(root.Get("output_index").Int()), int(root.Get("content_index").Int())}
		if eventType == "response.output_text.delta" {
			a.answerText(key, root.Get("delta"), false)
		} else {
			a.answerText(key, root.Get("text"), true)
		}
	case "response.content_part.done":
		part := root.Get("part")
		if part.Get("type").Str == "output_text" {
			a.answerText([2]int{int(root.Get("output_index").Int()), int(root.Get("content_index").Int())}, part.Get("text"), true)
		}
	case "response.output_item.done":
		a.answerItem(int(root.Get("output_index").Int()), root.Get("item"))
	case "response.completed", "response.done", "response.incomplete", "response.failed", "response.cancelled", "response.canceled":
		output := root.Get("response.output")
		if output.IsArray() {
			output.ForEach(func(i, item ojson.Result) bool { a.answerItem(int(i.Int()), item); return true })
		}
	}
}

func (a *ResponsesWSAudit) answerItem(index int, item ojson.Result) {
	if item.Get("type").Str != "message" {
		return
	}
	content := item.Get("content")
	if content.IsArray() {
		content.ForEach(func(i, part ojson.Result) bool {
			if part.Get("type").Str == "output_text" {
				a.answerText([2]int{index, int(i.Int())}, part.Get("text"), true)
			}
			return true
		})
	}
}

func (a *ResponsesWSAudit) answerText(key [2]int, text ojson.Result, snapshot bool) {
	if text.Type != ojson.String || strings.HasPrefix(strings.TrimSpace(text.Str), "data:") {
		return
	}
	part := a.answerParts[key]
	if part == nil {
		if text.Str == "" {
			return
		}
		if len(a.answerParts) >= maxWSAuditFrames || a.answerBytes >= a.byteLimit {
			a.answerTruncated = true
			return
		}
		part = &wsAnswerPart{}
		a.answerParts[key] = part
	}
	if snapshot {
		a.answerBytes -= part.Len()
		part.Reset()
		part.truncated = false
	} else if part.truncated {
		return
	}
	value := text.Str
	if limit := a.byteLimit - a.answerBytes; len(value) > limit {
		for limit > 0 && !utf8.RuneStart(value[limit]) {
			limit--
		}
		value = value[:limit]
		part.truncated = true
	}
	part.WriteString(value)
	a.answerBytes += len(value)
}

func (a *ResponsesWSAudit) Finish(outcome string, status int, delivered bool, closeCode int) error {
	if a == nil {
		return nil
	}
	var positions [][2]int
	for pos, part := range a.answerParts {
		if part.truncated {
			a.answerTruncated = true
		}
		if part.Len() > 0 {
			positions = append(positions, pos)
		}
	}
	sort.Slice(positions, func(i, j int) bool {
		if positions[i][0] != positions[j][0] {
			return positions[i][0] < positions[j][0]
		}
		return positions[i][1] < positions[j][1]
	})
	parts := make([]string, 0, len(positions))
	for _, pos := range positions {
		part := a.answerParts[pos]
		parts = append(parts, part.String())
	}
	answer := strings.Join(parts, "\n\n")
	if len(answer) > a.byteLimit {
		end := a.byteLimit
		for end > 0 && !utf8.RuneStart(answer[end]) {
			end--
		}
		answer = answer[:end]
		a.answerTruncated = true
	}
	a.ResponsePayload["aggregated_text"] = answer
	a.TracePayload["answer_truncated"] = a.answerTruncated
	a.TracePayload["outcome"] = outcome
	a.TracePayload["terminal_delivered"] = delivered
	if closeCode != 0 {
		a.TracePayload["close_code"] = closeCode
	}
	a.Audit.StatusCode = status
	a.Audit.Success = delivered && outcome == "completed"
	now := time.Now()
	a.Audit.UpdatedAt = now.Unix()
	a.Audit.FinishedAt = now.UnixMilli()
	a.Audit.LatencyMs = a.Audit.FinishedAt - a.Audit.StartedAt
	return a.persist()
}

// Unowned frames have no billing request. Store at most one metadata-only
// summary per connection under its handshake ID; turns use distinct IDs.
func RecordResponsesWSConnectionEvents(c *gin.Context, requestID string, rejected, idle, foreign int64) error {
	if !ShouldEnableRequestAudit() {
		return nil
	}
	now := time.Now()
	audit := &model.RequestAudit{RequestID: requestID, CreatedAt: now.Unix(), UpdatedAt: now.Unix(),
		FinishedAt: now.UnixMilli(), RouteGroup: "responses_ws_connection", Mode: GetRequestAuditMode(),
		Method: http.MethodGet, RoutePath: c.Request.URL.Path, UserId: c.GetInt("id"), TokenId: c.GetInt("token_id"),
		TracePayload: model.RequestAuditPayload(marshalAuditPart(map[string]any{
			"transport": "websocket", "connection_request_id": requestID, "rejected_events": rejected,
			"idle_upstream_frames": idle, "foreign_or_stale_frames": foreign,
		})),
	}
	model.SetRequestAuditAggregatedTextPreview(audit, nil)
	return model.UpsertRequestAudit(audit)
}
