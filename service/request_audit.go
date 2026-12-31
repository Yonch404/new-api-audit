package service

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"github.com/bytedance/gopkg/util/gopool"
	"github.com/gin-gonic/gin"
)

const (
	requestAuditContextKey = "request_audit_state"
	requestAuditTaskIDKey  = "request_audit_task_id"
	requestAuditMJIDKey    = "request_audit_mj_id"
)

type requestAuditState struct {
	Audit                   *model.RequestAudit
	RequestPayload          map[string]any
	UpstreamRequestPayload  map[string]any
	UpstreamResponsePayload map[string]any
	ResponsePayload         map[string]any
	TracePayload            map[string]any
	RelayInfo               *relaycommon.RelayInfo
	Writer                  *auditResponseWriter
	UpstreamResponseCapture *auditBodyCapture
	pendingHTTPAttempt      bool
	failedHTTPAttempt       map[string]any
}

func ensureRequestAuditState(state *requestAuditState) *requestAuditState {
	if state == nil {
		return nil
	}
	if state.Audit == nil {
		state.Audit = &model.RequestAudit{}
	}
	if state.RequestPayload == nil {
		state.RequestPayload = make(map[string]any)
	}
	if state.UpstreamRequestPayload == nil {
		state.UpstreamRequestPayload = make(map[string]any)
	}
	if state.UpstreamResponsePayload == nil {
		state.UpstreamResponsePayload = make(map[string]any)
	}
	if state.ResponsePayload == nil {
		state.ResponsePayload = make(map[string]any)
	}
	if state.TracePayload == nil {
		state.TracePayload = make(map[string]any)
	}
	return state
}

type auditResponseWriter struct {
	gin.ResponseWriter
	buffer       bytes.Buffer
	totalBytes   int64
	maxBytes     int
	truncated    bool
	firstWriteAt time.Time
	writeFailed  bool
}

type auditBodyCapture struct {
	io.ReadCloser
	closed     atomic.Bool
	payload    map[string]any
	buffer     bytes.Buffer
	totalBytes int64
	maxBytes   int
	truncated  bool
}

func (c *auditBodyCapture) Read(data []byte) (int, error) {
	read, err := c.ReadCloser.Read(data)
	if read > 0 {
		c.capture(data[:read])
	}
	if err != nil && err != io.EOF && !c.closed.Load() {
		c.payload["transport_error"] = err.Error()
	}
	return read, err
}

func (c *auditBodyCapture) Close() error {
	// Stream cleanup closes the body to interrupt an in-flight Read.
	c.closed.Store(true)
	return c.ReadCloser.Close()
}

func (c *auditBodyCapture) capture(data []byte) {
	if len(data) == 0 {
		return
	}
	c.totalBytes += int64(len(data))
	if c.truncated {
		return
	}
	remaining := c.maxBytes - c.buffer.Len()
	if remaining <= 0 {
		c.truncated = true
		return
	}
	if len(data) > remaining {
		_, _ = c.buffer.Write(data[:remaining])
		c.truncated = true
		return
	}
	_, _ = c.buffer.Write(data)
}

func (w *auditResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *auditResponseWriter) Write(data []byte) (int, error) {
	n, err := w.ResponseWriter.Write(data)
	w.writeFailed = w.writeFailed || err != nil || n != len(data)
	w.capture(data[:n])
	return n, err
}

func (w *auditResponseWriter) WriteString(s string) (int, error) {
	n, err := w.ResponseWriter.WriteString(s)
	w.writeFailed = w.writeFailed || err != nil || n != len(s)
	w.capture(common.StringToByteSlice(s[:n]))
	return n, err
}

func (w *auditResponseWriter) capture(data []byte) {
	if len(data) == 0 {
		return
	}
	if w.firstWriteAt.IsZero() {
		w.firstWriteAt = time.Now()
	}
	w.totalBytes += int64(len(data))
	if w.truncated {
		return
	}
	remaining := w.maxBytes - w.buffer.Len()
	if remaining <= 0 {
		w.truncated = true
		return
	}
	if len(data) > remaining {
		_, _ = w.buffer.Write(data[:remaining])
		w.truncated = true
		return
	}
	_, _ = w.buffer.Write(data)
}

func (w *auditResponseWriter) Bytes() []byte {
	return w.buffer.Bytes()
}

func ShouldEnableRequestAudit() bool {
	return operation_setting.SelfUseModeEnabled || operation_setting.DemoSiteEnabled
}

func GetRequestAuditMode() string {
	switch {
	case operation_setting.SelfUseModeEnabled:
		return "self"
	case operation_setting.DemoSiteEnabled:
		return "demo"
	default:
		return "external"
	}
}

func GetRequestAuditRetentionDays() int {
	return common.GetEnvOrDefault("REQUEST_AUDIT_RETENTION_DAYS", 30)
}

func getRequestAuditMaxTextBytes() int {
	return common.GetEnvOrDefault("REQUEST_AUDIT_MAX_TEXT_BYTES", 4<<20)
}

func BeginRequestAudit(c *gin.Context, routeGroup string) *requestAuditState {
	if c == nil || !ShouldEnableRequestAudit() {
		return nil
	}
	requestID := c.GetString(common.RequestIdKey)
	if requestID == "" {
		requestID = common.GetTimeString() + common.GetRandomString(8)
		c.Set(common.RequestIdKey, requestID)
	}
	state := ensureRequestAuditState(&requestAuditState{
		Audit: &model.RequestAudit{
			RequestID:  requestID,
			CreatedAt:  common.GetTimestamp(),
			UpdatedAt:  common.GetTimestamp(),
			StartedAt:  time.Now().UnixMilli(),
			RouteGroup: routeGroup,
			RoutePath:  c.Request.URL.Path,
			Method:     c.Request.Method,
			Mode:       GetRequestAuditMode(),
			UserId:     c.GetInt("id"),
			Username:   c.GetString("username"),
			Group:      c.GetString("group"),
			TokenId:    c.GetInt("token_id"),
			TokenName:  c.GetString("token_name"),
		},
	})
	state.Writer = &auditResponseWriter{
		ResponseWriter: c.Writer,
		maxBytes:       getRequestAuditMaxTextBytes(),
	}
	c.Writer = state.Writer
	c.Set(requestAuditContextKey, state)
	captureRequestAuditRequest(c, state)
	return state
}

func GetRequestAuditState(c *gin.Context) *requestAuditState {
	if c == nil {
		return nil
	}
	v, ok := c.Get(requestAuditContextKey)
	if !ok {
		return nil
	}
	state, _ := v.(*requestAuditState)
	return ensureRequestAuditState(state)
}

func CaptureRequestAuditRelayInfo(c *gin.Context, info *relaycommon.RelayInfo) {
	state := GetRequestAuditState(c)
	if state == nil || info == nil {
		return
	}
	state.RelayInfo = info
	upstreamModelName := ""
	supportStreamOptions := false
	isModelMapped := false
	if info.ChannelMeta != nil {
		upstreamModelName = info.ChannelMeta.UpstreamModelName
		supportStreamOptions = info.ChannelMeta.SupportStreamOptions
		isModelMapped = info.ChannelMeta.IsModelMapped
	}
	state.Audit.RelayFormat = string(info.RelayFormat)
	state.Audit.RelayMode = info.RelayMode
	state.Audit.IsStream = info.IsStream
	state.Audit.IsPlayground = info.IsPlayground
	state.Audit.ModelName = info.OriginModelName
	state.Audit.UpstreamModelName = upstreamModelName
	state.Audit.Group = info.UsingGroup
	state.Audit.TokenId = info.TokenId
	state.Audit.UserId = info.UserId
	state.Audit.Username = common.GetStringIfEmpty(state.Audit.Username, c.GetString("username"))
	state.TracePayload["request_conversion"] = info.RequestConversionChain
	state.TracePayload["final_request_relay_format"] = info.GetFinalRequestRelayFormat()
	state.TracePayload["model_resolution"] = map[string]any{
		"requested_model": info.OriginModelName,
		"upstream_model":  upstreamModelName,
		"is_model_mapped": isModelMapped,
	}
	state.TracePayload["billing"] = map[string]any{
		"billing_source":                 info.BillingSource,
		"subscription_id":                info.SubscriptionId,
		"subscription_pre_consumed":      info.SubscriptionPreConsumed,
		"subscription_post_delta":        info.SubscriptionPostDelta,
		"subscription_plan_id":           info.SubscriptionPlanId,
		"subscription_plan_title":        info.SubscriptionPlanTitle,
		"subscription_total":             info.SubscriptionAmountTotal,
		"subscription_used_after_pre":    info.SubscriptionAmountUsedAfterPreConsume,
		"final_pre_consumed_quota":       info.FinalPreConsumedQuota,
		"reasoning_effort":               info.ReasoningEffort,
		"should_include_usage":           info.ShouldIncludeUsage,
		"support_stream_options":         supportStreamOptions,
		"use_price":                      info.PriceData.UsePrice,
		"model_ratio":                    info.PriceData.ModelRatio,
		"completion_ratio":               info.PriceData.CompletionRatio,
		"model_price":                    info.PriceData.ModelPrice,
		"group_ratio":                    info.PriceData.GroupRatioInfo.GroupRatio,
		"group_special_ratio":            info.PriceData.GroupRatioInfo.GroupSpecialRatio,
		"cache_ratio":                    info.PriceData.CacheRatio,
		"cache_creation_ratio":           info.PriceData.CacheCreationRatio,
		"cache_creation_ratio_5m":        info.PriceData.CacheCreation5mRatio,
		"cache_creation_ratio_1h":        info.PriceData.CacheCreation1hRatio,
		"other_ratios":                   info.PriceData.OtherRatios(),
		"price_data_quota":               info.PriceData.Quota,
		"price_data_quota_to_preconsume": info.PriceData.QuotaToPreConsume,
	}
	if info.ChannelMeta != nil {
		state.Audit.ChannelId = info.ChannelId
		state.Audit.ChannelName = c.GetString("channel_name")
		state.Audit.ChannelType = info.ChannelType
		channel := map[string]any{
			"channel_id":               info.ChannelId,
			"channel_name":             c.GetString("channel_name"),
			"channel_type":             info.ChannelType,
			"channel_is_multi_key":     info.ChannelIsMultiKey,
			"channel_multi_key_index":  info.ChannelMultiKeyIndex,
			"api_type":                 info.ApiType,
			"api_version":              info.ApiVersion,
			"organization":             info.Organization,
			"upstream_model_name":      info.UpstreamModelName,
			"is_model_mapped":          info.IsModelMapped,
			"channel_base_url":         info.ChannelBaseUrl,
			"headers_override":         info.HeadersOverride,
			"runtime_headers_override": info.RuntimeHeadersOverride,
			"param_override":           info.ParamOverride,
		}
		state.TracePayload["channel"] = channel
	}
}

func CaptureRequestAuditUpstreamRequest(c *gin.Context, req *http.Request) {
	state := GetRequestAuditState(c)
	if state == nil || req == nil {
		return
	}

	// The last wire exchange stays in the top-level detail. Move a failed
	// exchange into its own attempt only when another request replaces it.
	if previous := state.failedHTTPAttempt; previous != nil {
		previous["upstream_request"] = state.UpstreamRequestPayload
		if len(state.UpstreamResponsePayload) > 0 {
			finalizeRequestAuditUpstreamResponse(state)
			previous["upstream_response"] = state.UpstreamResponsePayload
		}
		state.failedHTTPAttempt = nil
	}
	state.pendingHTTPAttempt = true
	payload := map[string]any{
		"method":       req.Method,
		"headers":      auditHeaders(req.Header),
		"content_type": req.Header.Get("Content-Type"),
	}
	if req.URL != nil {
		payload["url"] = req.URL.String()
		payload["query"] = req.URL.Query()
	}
	state.UpstreamRequestPayload = payload
	state.UpstreamResponsePayload = make(map[string]any)
	state.UpstreamResponseCapture = nil

	if req.Body == nil {
		payload["body_kind"] = "none"
		return
	}
	size := req.ContentLength
	if size == 0 && req.Body != http.NoBody {
		// net/http also uses zero for a stream whose length is unknown.
		size = -1
	}
	if size >= 0 {
		payload["body_size"] = size
	}
	contentType := req.Header.Get("Content-Type")
	if isBinaryContentType(contentType) || strings.Contains(strings.ToLower(contentType), "multipart/form-data") {
		payload["body_kind"] = "binary"
		payload["body_meta"] = map[string]any{
			"size":         size,
			"content_type": contentType,
		}
		return
	}
	if req.GetBody == nil {
		payload["body_kind"] = "unavailable"
		payload["body_error"] = "request body is not replayable"
		return
	}

	body, err := req.GetBody()
	if err != nil {
		payload["body_kind"] = "unavailable"
		payload["body_error"] = err.Error()
		return
	}
	defer body.Close()
	bodyBytes, truncated, err := readAuditBody(body)
	if err != nil {
		payload["body_kind"] = "unavailable"
		payload["body_error"] = err.Error()
		return
	}
	if size < 0 && !truncated {
		size = int64(len(bodyBytes))
	}
	populateAuditBody(payload, bodyBytes, size, truncated, contentType)
	if bodyJSON, ok := payload["body_json"].(map[string]any); ok {
		if modelName, ok := bodyJSON["model"].(string); ok && strings.TrimSpace(modelName) != "" {
			state.Audit.UpstreamModelName = strings.TrimSpace(modelName)
		}
	}
}

func CaptureRequestAuditHTTPTransportError(c *gin.Context, err error) {
	state := GetRequestAuditState(c)
	if state != nil && state.pendingHTTPAttempt && err != nil {
		state.UpstreamResponsePayload["transport_error"] = err.Error()
	}
}

func CaptureRequestAuditUpstreamResponse(c *gin.Context, resp *http.Response) {
	state := GetRequestAuditState(c)
	if state == nil || resp == nil {
		return
	}
	payload := map[string]any{
		"status_code":  resp.StatusCode,
		"status":       resp.Status,
		"headers":      auditHeaders(resp.Header),
		"content_type": resp.Header.Get("Content-Type"),
	}
	if resp.ContentLength >= 0 {
		payload["body_size"] = resp.ContentLength
	}
	state.UpstreamResponsePayload = payload
	if resp.Body == nil {
		payload["body_kind"] = "none"
		return
	}
	capture := &auditBodyCapture{
		ReadCloser: resp.Body,
		payload:    payload,
		maxBytes:   getRequestAuditMaxTextBytes(),
	}
	state.UpstreamResponseCapture = capture
	resp.Body = capture
}

func AppendRequestAuditAttempt(c *gin.Context, channelID int, channelName string, channelType int, retryIndex int, err error) {
	state := GetRequestAuditState(c)
	if state == nil {
		return
	}
	attempts, _ := state.TracePayload["attempts"].([]map[string]any)
	entry := map[string]any{
		"retry_index":  retryIndex,
		"channel_id":   channelID,
		"channel_name": channelName,
		"channel_type": channelType,
	}
	if err != nil {
		if message := err.Error(); message != "" {
			entry["error"] = message
		}
	}
	if state.pendingHTTPAttempt {
		state.pendingHTTPAttempt = false
		if transportError, ok := state.UpstreamResponsePayload["transport_error"].(string); ok {
			entry["error"] = transportError
		}
		statusCode, _ := state.UpstreamResponsePayload["status_code"].(int)
		if _, failed := entry["error"]; failed || statusCode >= http.StatusMultipleChoices {
			entry["url"] = state.UpstreamRequestPayload["url"]
			state.failedHTTPAttempt = entry
		}
	}
	if handshake, ok := state.TracePayload["upstream_handshake"].(map[string]any); ok {
		entry["handshake"] = handshake
		if dialError, ok := handshake["error"].(string); ok {
			entry["error"] = dialError
		}
		delete(state.TracePayload, "upstream_handshake")
	}
	attempts = append(attempts, entry)
	state.TracePayload["attempts"] = attempts
	state.Audit.RetryCount = len(attempts) - 1
}

func SetRequestAuditTaskID(c *gin.Context, taskID string) {
	if taskID == "" {
		return
	}
	state := GetRequestAuditState(c)
	if state == nil {
		return
	}
	state.Audit.TaskID = taskID
	state.TracePayload["task_id"] = taskID
	c.Set(requestAuditTaskIDKey, taskID)
}

func SetRequestAuditRouteGroup(c *gin.Context, routeGroup string) {
	if routeGroup == "" {
		return
	}
	state := GetRequestAuditState(c)
	if state == nil {
		return
	}
	state.Audit.RouteGroup = routeGroup
}

func SetRequestAuditMJID(c *gin.Context, mjID string) {
	if mjID == "" {
		return
	}
	state := GetRequestAuditState(c)
	if state == nil {
		return
	}
	state.Audit.MjID = mjID
	state.TracePayload["mj_id"] = mjID
	c.Set(requestAuditMJIDKey, mjID)
}

func CaptureRequestAuditError(c *gin.Context, err error) {
	state := GetRequestAuditState(c)
	if state == nil || err == nil {
		return
	}
	state.TracePayload["error"] = map[string]any{
		"message": err.Error(),
	}
}

func FinishRequestAudit(c *gin.Context) error {
	state := GetRequestAuditState(c)
	if state == nil {
		return nil
	}
	state.Audit.UpdatedAt = common.GetTimestamp()
	state.Audit.FinishedAt = time.Now().UnixMilli()
	state.Audit.LatencyMs = state.Audit.FinishedAt - state.Audit.StartedAt
	state.Audit.StatusCode = c.Writer.Status()
	state.Audit.Success = c.Writer.Status() > 0 && c.Writer.Status() < http.StatusBadRequest
	if state.Writer != nil && !state.Writer.firstWriteAt.IsZero() {
		state.Audit.FirstResponseMs = state.Writer.firstWriteAt.UnixMilli() - state.Audit.StartedAt
	}
	if state.Audit.TaskID == "" {
		if taskID, ok := c.Get(requestAuditTaskIDKey); ok {
			state.Audit.TaskID = common.Interface2String(taskID)
		}
	}
	if state.Audit.MjID == "" {
		if mjID, ok := c.Get(requestAuditMJIDKey); ok {
			state.Audit.MjID = common.Interface2String(mjID)
		}
	}
	captureRequestAuditResponse(c, state)
	finalizeRequestAuditUpstreamResponse(state)
	return state.persist()
}

func (state *requestAuditState) persist() error {
	attachLinkedLogs(state)
	syncRequestAuditRelayInfo(state)
	model.SetRequestAuditQuestionPreview(state.Audit, state.RequestPayload)
	model.SetRequestAuditAggregatedTextPreview(state.Audit, state.ResponsePayload)
	state.TracePayload["upstream_request"] = state.UpstreamRequestPayload
	state.TracePayload["upstream_response"] = state.UpstreamResponsePayload
	state.Audit.RequestPayload = model.RequestAuditPayload(marshalAuditPart(state.RequestPayload))
	state.Audit.ResponsePayload = model.RequestAuditPayload(marshalAuditPart(state.ResponsePayload))
	state.Audit.TracePayload = model.RequestAuditPayload(marshalAuditPart(state.TracePayload))
	return model.UpsertRequestAudit(state.Audit)
}

func marshalAuditPart(v any) string {
	if v == nil {
		return ""
	}
	data, err := common.Marshal(v)
	if err != nil {
		return ""
	}
	return string(data)
}

func attachLinkedLogs(state *requestAuditState) {
	if state == nil || state.Audit == nil || state.Audit.RequestID == "" {
		return
	}
	logs, err := model.GetRequestLogsByRequestID(state.Audit.RequestID)
	if err != nil || len(logs) == 0 {
		return
	}
	model.FormatAdminLogs(logs)
	items := make([]map[string]any, 0, len(logs))
	for _, logItem := range logs {
		if logItem == nil {
			continue
		}
		otherPayload := safeParseJSON(logItem.Other)
		applyRequestAuditMetadataFromLinkedLog(state, logItem, otherPayload)
		items = append(items, map[string]any{
			"id":                logItem.Id,
			"type":              logItem.Type,
			"created_at":        logItem.CreatedAt,
			"content":           logItem.Content,
			"model_name":        logItem.ModelName,
			"quota":             logItem.Quota,
			"prompt_tokens":     logItem.PromptTokens,
			"completion_tokens": logItem.CompletionTokens,
			"use_time":          logItem.UseTime,
			"is_stream":         logItem.IsStream,
			"channel_id":        logItem.ChannelId,
			"token_id":          logItem.TokenId,
			"group":             logItem.Group,
			"other":             otherPayload,
		})
	}
	state.TracePayload["linked_logs"] = items
}

func applyRequestAuditMetadataFromLinkedLog(state *requestAuditState, logItem *model.Log, otherPayload any) {
	if state == nil || state.Audit == nil || logItem == nil {
		return
	}
	if state.Audit.ModelName == "" && logItem.ModelName != "" {
		state.Audit.ModelName = logItem.ModelName
	}
	otherMap, ok := otherPayload.(map[string]any)
	if !ok {
		return
	}
	upstreamModelName := common.Interface2String(otherMap["upstream_model_name"])
	if upstreamModelName != "" && state.Audit.UpstreamModelName == "" {
		state.Audit.UpstreamModelName = upstreamModelName
	}
	if state.Audit.ChannelName == "" {
		state.Audit.ChannelName = common.Interface2String(otherMap["use_channel_name"])
	}
}

func syncRequestAuditRelayInfo(state *requestAuditState) {
	if state == nil || state.Audit == nil || state.RelayInfo == nil {
		return
	}
	info := state.RelayInfo
	state.Audit.ModelName = common.GetStringIfEmpty(state.Audit.ModelName, info.OriginModelName)

	upstreamModelName := state.Audit.UpstreamModelName
	isModelMapped := false
	if info.ChannelMeta != nil {
		if upstreamModelName == "" {
			upstreamModelName = info.ChannelMeta.UpstreamModelName
		}
		isModelMapped = info.ChannelMeta.IsModelMapped
	}
	if upstreamModelName == "" {
		if responseBody, ok := state.ResponsePayload["body_json"].(map[string]any); ok {
			if modelName, ok := responseBody["model"].(string); ok {
				upstreamModelName = modelName
			}
		}
	}
	if upstreamModelName != "" {
		state.Audit.UpstreamModelName = upstreamModelName
	}
	state.TracePayload["model_resolution"] = map[string]any{
		"requested_model": state.Audit.ModelName,
		"upstream_model":  state.Audit.UpstreamModelName,
		"is_model_mapped": isModelMapped || (state.Audit.UpstreamModelName != "" && state.Audit.UpstreamModelName != state.Audit.ModelName),
	}
}

type auditClientInputKey struct{}

type auditClientInput struct {
	headers http.Header
	url     url.URL
}

// PreserveRequestAuditInput saves the client values before middleware converts
// a vendor credential, removes a query parameter or decompresses a request.
func PreserveRequestAuditInput(c *gin.Context) {
	if !ShouldEnableRequestAudit() {
		return
	}
	ctx := c.Request.Context()
	if ctx.Value(auditClientInputKey{}) == nil {
		input := auditClientInput{headers: c.Request.Header.Clone(), url: *c.Request.URL}
		c.Request = c.Request.WithContext(context.WithValue(ctx, auditClientInputKey{}, input))
	}
}

func captureRequestAuditRequest(c *gin.Context, state *requestAuditState) {
	headers, requestURL := c.Request.Header, c.Request.URL
	if snapshot, ok := c.Request.Context().Value(auditClientInputKey{}).(auditClientInput); ok {
		headers, requestURL = snapshot.headers, &snapshot.url
	}
	state.RequestPayload["headers"] = auditHeaders(headers)
	state.RequestPayload["url"] = requestURL.String()
	state.RequestPayload["host"] = c.Request.Host
	state.RequestPayload["query"] = requestURL.Query()
	state.RequestPayload["remote_ip"] = c.ClientIP()
	contentType := c.ContentType()
	state.RequestPayload["content_type"] = contentType
	if c.Request.Method == http.MethodGet || c.Request.Method == http.MethodDelete || c.Request.Body == nil {
		state.RequestPayload["body_kind"] = "none"
		return
	}
	if strings.Contains(contentType, "multipart/form-data") {
		form, err := common.ParseMultipartFormReusable(c)
		if err != nil {
			state.RequestPayload["body_kind"] = "multipart"
			state.RequestPayload["body_error"] = err.Error()
			return
		}
		state.RequestPayload["body_kind"] = "multipart"
		defer form.RemoveAll()
		state.RequestPayload["body_form"], state.RequestPayload["body_truncated"] = auditMultipartValues(form)
		state.RequestPayload["body_files"] = extractMultipartFiles(form)
		return
	}
	storage, err := common.GetBodyStorage(c)
	if err != nil {
		state.RequestPayload["body_kind"] = "unavailable"
		state.RequestPayload["body_error"] = err.Error()
		return
	}
	// Relay handlers may read the body directly after the audit hook. The
	// snapshot uses an independent cursor, including for disk-backed uploads.
	c.Request.Body = io.NopCloser(storage)
	if isBinaryContentType(contentType) {
		populateAuditBody(state.RequestPayload, nil, storage.Size(), false, contentType)
		return
	}
	body, err := storage.NewReader()
	if err != nil {
		state.RequestPayload["body_kind"] = "unavailable"
		state.RequestPayload["body_error"] = err.Error()
		return
	}
	defer body.Close()
	bodyBytes, truncated, err := readAuditBody(body)
	if err != nil {
		state.RequestPayload["body_kind"] = "unavailable"
		state.RequestPayload["body_error"] = err.Error()
		return
	}
	populateAuditBody(state.RequestPayload, bodyBytes, storage.Size(), truncated, contentType)
}

func captureRequestAuditResponse(c *gin.Context, state *requestAuditState) {
	state.ResponsePayload["headers"] = auditHeaders(c.Writer.Header())
	contentType := c.Writer.Header().Get("Content-Type")
	state.ResponsePayload["content_type"] = contentType
	if state.Writer == nil {
		state.ResponsePayload["body_kind"] = "unknown"
		return
	}
	if state.Writer.writeFailed {
		state.Audit.Success = false
		state.TracePayload["client_write_failed"] = true
	}
	populateAuditBody(state.ResponsePayload, state.Writer.Bytes(), state.Writer.totalBytes, state.Writer.truncated, contentType)
}

func finalizeRequestAuditUpstreamResponse(state *requestAuditState) {
	if state == nil || state.UpstreamResponsePayload == nil {
		return
	}
	capture := state.UpstreamResponseCapture
	if capture == nil {
		if _, exists := state.UpstreamResponsePayload["body_kind"]; !exists {
			state.UpstreamResponsePayload["body_kind"] = "unavailable"
		}
		return
	}
	contentType, _ := state.UpstreamResponsePayload["content_type"].(string)
	populateAuditBody(
		state.UpstreamResponsePayload,
		capture.buffer.Bytes(),
		capture.totalBytes,
		capture.truncated,
		contentType,
	)
}

func readAuditBody(reader io.Reader) ([]byte, bool, error) {
	limit := max(0, getRequestAuditMaxTextBytes())
	body, err := io.ReadAll(io.LimitReader(reader, int64(limit)))
	if err != nil || len(body) < limit {
		return body, false, err
	}
	var extra [1]byte
	n, err := io.ReadFull(reader, extra[:])
	if err == io.EOF {
		err = nil
	}
	return body, n > 0, err
}

func populateAuditBody(payload map[string]any, bodyBytes []byte, totalBytes int64, truncated bool, contentType string) {
	if payload == nil {
		return
	}
	payload["body_size"] = totalBytes
	payload["body_truncated"] = truncated
	if isBinaryContentType(contentType) {
		payload["body_kind"] = "binary"
		payload["body_meta"] = map[string]any{"size": totalBytes, "content_type": contentType}
		return
	}
	if len(bodyBytes) == 0 {
		payload["body_kind"] = "empty"
		return
	}
	// The byte limit is applied while reading. Avoid an incomplete UTF-8
	// sequence at the cutoff, which would be replaced by JSON encoding.
	text := bodyBytes
	if truncated && len(text) > 0 {
		start := len(text) - 1
		for start > 0 && !utf8.RuneStart(text[start]) {
			start--
		}
		if !utf8.FullRune(text[start:]) {
			text = text[:start]
		}
	}
	payload["body_text"] = string(text)
	contentType = strings.ToLower(contentType)
	if strings.Contains(contentType, "text/event-stream") {
		payload["body_kind"] = "event_stream"
		return
	}
	if strings.Contains(contentType, "application/x-www-form-urlencoded") {
		payload["body_kind"] = "form"
		if !truncated {
			if values, err := url.ParseQuery(string(bodyBytes)); err == nil {
				payload["body_form"] = values
			}
		}
		return
	}
	if !truncated {
		if value, err := common.DecodeJsonValue(bytes.NewReader(bodyBytes)); err == nil {
			payload["body_kind"] = "json"
			payload["body_json"] = value
			return
		}
	}
	trimmed := bytes.TrimSpace(bodyBytes)
	if strings.Contains(contentType, "json") || bytes.HasPrefix(trimmed, []byte("{")) || bytes.HasPrefix(trimmed, []byte("[")) {
		payload["body_kind"] = "json"
		return
	}
	payload["body_kind"] = "text"
}

func auditHeaders(headers http.Header) map[string]any {
	result := make(map[string]any, len(headers))
	for key, values := range headers {
		if len(values) == 1 {
			result[key] = values[0]
		} else {
			result[key] = slices.Clone(values)
		}
	}
	return result
}

func auditMultipartValues(form *multipart.Form) (map[string][]string, bool) {
	remaining := max(0, getRequestAuditMaxTextBytes())
	for key, values := range form.Value {
		remaining -= len(key)
		for _, value := range values {
			remaining -= len(value)
			if remaining < 0 {
				return nil, true
			}
		}
	}
	return form.Value, false
}

func extractMultipartFiles(form *multipart.Form) []map[string]any {
	if form == nil || len(form.File) == 0 {
		return []map[string]any{}
	}
	files := make([]map[string]any, 0)
	for field, headers := range form.File {
		for _, header := range headers {
			files = append(files, map[string]any{
				"field":        field,
				"filename":     header.Filename,
				"size":         header.Size,
				"mime_type":    header.Header.Get("Content-Type"),
				"ext":          filepath.Ext(header.Filename),
				"content_type": header.Header.Get("Content-Type"),
			})
		}
	}
	return files
}

func isBinaryContentType(contentType string) bool {
	contentType = strings.ToLower(strings.TrimSpace(contentType))
	switch {
	case contentType == "":
		return false
	case strings.HasPrefix(contentType, "image/"):
		return true
	case strings.HasPrefix(contentType, "audio/"):
		return true
	case strings.HasPrefix(contentType, "video/"):
		return true
	case strings.Contains(contentType, "octet-stream"):
		return true
	case strings.Contains(contentType, "application/pdf"):
		return true
	default:
		return false
	}
}

func safeParseJSON(raw string) any {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	value, err := common.DecodeJsonValue(strings.NewReader(raw))
	if err != nil {
		return raw
	}
	return value
}

func StartRequestAuditQuestionBackfill() {
	if !common.IsMasterNode {
		return
	}
	gopool.Go(func() {
		ctx := context.Background()
		var beforeID int64
		for {
			next, err := model.BackfillRequestAuditQuestions(ctx, beforeID, 32)
			if err != nil {
				logger.LogWarn(ctx, common.LogText("request audit question backfill failed: %v", err))
				time.Sleep(time.Minute)
				continue
			}
			if next == 0 {
				return
			}
			beforeID = next
			time.Sleep(250 * time.Millisecond)
		}
	})
}

func StartRequestAuditCleanupTask() {
	startCleanupTaskForRetention(
		"request_audit_cleanup",
		time.Hour,
		func() error {
			days := GetRequestAuditRetentionDays()
			if days <= 0 {
				return nil
			}
			target := time.Now().Add(-time.Duration(days) * 24 * time.Hour).Unix()
			_, err := model.DeleteOldRequestAudits(context.Background(), target, 500)
			return err
		},
	)
}

func startCleanupTaskForRetention(name string, interval time.Duration, fn func() error) {
	if !common.IsMasterNode {
		return
	}
	gopool.Go(func() {
		logger.LogInfo(context.Background(), fmt.Sprintf("%s task started: interval=%s", name, interval))
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			if err := fn(); err != nil {
				logger.LogWarn(context.Background(), fmt.Sprintf("%s failed: %v", name, err))
			}
			<-ticker.C
		}
	})
}
