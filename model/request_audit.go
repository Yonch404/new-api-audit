package model

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/MoeForge/moego/ojson"
	"github.com/QuantumNous/new-api/common"
	"github.com/tidwall/gjson"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

const (
	// RequestAuditAggregatedTextPreviewKey stores the internal list preview inside the response payload.
	RequestAuditAggregatedTextPreviewKey = "_aggregated_text_preview"

	taskAuditOrderExpr = "CASE " +
		"WHEN route_group = 'task_submit' THEN 0 " +
		"WHEN route_group = 'task_fetch' THEN 1 " +
		"WHEN route_group = 'task_content' THEN 2 " +
		"ELSE 3 END, id DESC"
	mjAuditOrderExpr = "CASE " +
		"WHEN route_group = 'midjourney_submit' THEN 0 " +
		"WHEN route_group = 'midjourney_fetch' THEN 1 " +
		"WHEN route_group = 'midjourney_image_seed' THEN 2 " +
		"WHEN route_group = 'midjourney_notify' THEN 3 " +
		"ELSE 4 END, id DESC"
)

const requestAuditTextPreviewRuneLimit = 240

type RequestAudit struct {
	ID                    int64               `json:"id" gorm:"primaryKey;autoIncrement"`
	CreatedAt             int64               `json:"created_at" gorm:"bigint;index:idx_request_audits_created_at"`
	UpdatedAt             int64               `json:"updated_at" gorm:"bigint"`
	RequestID             string              `json:"request_id" gorm:"type:varchar(64);uniqueIndex"`
	UserId                int                 `json:"user_id" gorm:"index"`
	Username              string              `json:"username" gorm:"type:varchar(64);index;default:''"`
	Mode                  string              `json:"mode" gorm:"type:varchar(16);index;default:''"`
	RouteGroup            string              `json:"route_group" gorm:"type:varchar(32);index;default:''"`
	RoutePath             string              `json:"route_path" gorm:"type:varchar(255);index;default:''"`
	Method                string              `json:"method" gorm:"type:varchar(16);default:''"`
	StatusCode            int                 `json:"status_code" gorm:"index"`
	Success               bool                `json:"success" gorm:"index"`
	RelayFormat           string              `json:"relay_format" gorm:"type:varchar(32);index;default:''"`
	RelayMode             int                 `json:"relay_mode" gorm:"index"`
	IsStream              bool                `json:"is_stream"`
	IsPlayground          bool                `json:"is_playground"`
	ModelName             string              `json:"model_name" gorm:"type:varchar(128);index;default:''"`
	UpstreamModelName     string              `json:"upstream_model_name" gorm:"type:varchar(128);default:''"`
	Group                 string              `json:"group" gorm:"column:group;type:varchar(64);index;default:''"`
	TokenId               int                 `json:"token_id" gorm:"index"`
	TokenName             string              `json:"token_name" gorm:"type:varchar(128);index;default:''"`
	ChannelId             int                 `json:"channel_id" gorm:"index"`
	ChannelName           string              `json:"channel_name" gorm:"type:varchar(128);default:''"`
	ChannelType           int                 `json:"channel_type" gorm:"index"`
	TaskID                string              `json:"task_id" gorm:"type:varchar(191);index;default:''"`
	MjID                  string              `json:"mj_id" gorm:"type:varchar(191);index;default:''"`
	StartedAt             int64               `json:"started_at" gorm:"bigint;index"`
	FinishedAt            int64               `json:"finished_at" gorm:"bigint;index"`
	LatencyMs             int64               `json:"latency_ms"`
	FirstResponseMs       int64               `json:"first_response_ms"`
	RetryCount            int                 `json:"retry_count"`
	QuestionTextPreview   *string             `json:"question_text_preview,omitempty" gorm:"type:varchar(1024)"`
	AggregatedTextPreview *string             `json:"aggregated_text_preview,omitempty" gorm:"type:varchar(1024)"`
	RequestPayload        RequestAuditPayload `json:"request_payload"`
	ResponsePayload       RequestAuditPayload `json:"response_payload"`
	TracePayload          RequestAuditPayload `json:"trace_payload"`
}

type RequestAuditPayload string

type RequestAuditPayloadFields uint8

const (
	RequestAuditRequestPayload RequestAuditPayloadFields = 1 << iota
	RequestAuditResponsePayload
	RequestAuditTracePayload
	RequestAuditAllPayloads = RequestAuditRequestPayload | RequestAuditResponsePayload | RequestAuditTracePayload
)

func (RequestAuditPayload) GormDataType() string {
	return "text"
}

func (RequestAuditPayload) GormDBDataType(db *gorm.DB, _ *schema.Field) string {
	if db != nil && db.Dialector != nil && db.Dialector.Name() == "mysql" {
		return "LONGTEXT"
	}
	return "TEXT"
}

// ClickHouse stores usage logs, while request audits rely on relational
// uniqueness, updates and retention deletes.
func requestAuditDB() *gorm.DB {
	if common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		return DB
	}
	return LOG_DB
}

func UpsertRequestAudit(audit *RequestAudit) error {
	if audit == nil {
		return nil
	}
	return requestAuditDB().Save(audit).Error
}

func GetRequestAuditByRequestID(requestID string) (*RequestAudit, error) {
	var audit RequestAudit
	err := requestAuditDB().Where("request_id = ?", requestID).First(&audit).Error
	if err != nil {
		return nil, err
	}
	return &audit, nil
}

func GetRequestAuditOverviewByRequestID(requestID string) (*RequestAudit, error) {
	var audit RequestAudit
	err := requestAuditOverviewQuery().Where("request_id = ?", requestID).First(&audit).Error
	if err != nil {
		return nil, err
	}
	return &audit, nil
}

func GetPreferredRequestAuditByTaskID(taskID string) (*RequestAudit, error) {
	var audit RequestAudit
	err := requestAuditOverviewQuery().Where("task_id = ?", taskID).Order(taskAuditOrderExpr).First(&audit).Error
	if err != nil {
		return nil, err
	}
	return &audit, nil
}

func GetPreferredRequestAuditByMJID(mjID string) (*RequestAudit, error) {
	var audit RequestAudit
	err := requestAuditOverviewQuery().Where("mj_id = ?", mjID).Order(mjAuditOrderExpr).First(&audit).Error
	if err != nil {
		return nil, err
	}
	return &audit, nil
}

func ListRequestAuditsByTaskID(taskID string, limit int) ([]*RequestAudit, error) {
	if limit <= 0 {
		limit = 10
	}
	var audits []*RequestAudit
	err := requestAuditOverviewQuery().Where("task_id = ?", taskID).Order(taskAuditOrderExpr).Limit(limit).Find(&audits).Error
	if err != nil {
		return nil, err
	}
	return audits, nil
}

func ListRequestAuditsByMJID(mjID string, limit int) ([]*RequestAudit, error) {
	if limit <= 0 {
		limit = 10
	}
	var audits []*RequestAudit
	err := requestAuditOverviewQuery().Where("mj_id = ?", mjID).Order(mjAuditOrderExpr).Limit(limit).Find(&audits).Error
	if err != nil {
		return nil, err
	}
	return audits, nil
}

func requestAuditOverviewQuery() *gorm.DB {
	return requestAuditDB().Omit("RequestPayload", "ResponsePayload", "TracePayload")
}

func LoadRequestAuditPayloads(audit *RequestAudit, fields RequestAuditPayloadFields) error {
	if audit == nil || audit.RequestID == "" || fields == 0 {
		return nil
	}

	columns := make([]string, 0, 3)
	if fields&RequestAuditRequestPayload != 0 {
		columns = append(columns, "request_payload")
	}
	if fields&RequestAuditResponsePayload != 0 {
		columns = append(columns, "response_payload")
	}
	if fields&RequestAuditTracePayload != 0 {
		columns = append(columns, "trace_payload")
	}

	var payloads RequestAudit
	if err := requestAuditDB().Select(columns).Where("request_id = ?", audit.RequestID).First(&payloads).Error; err != nil {
		return err
	}
	if fields&RequestAuditRequestPayload != 0 {
		audit.RequestPayload = payloads.RequestPayload
	}
	if fields&RequestAuditResponsePayload != 0 {
		audit.ResponsePayload = payloads.ResponsePayload
	}
	if fields&RequestAuditTracePayload != 0 {
		audit.TracePayload = payloads.TracePayload
	}
	return nil
}

// BackfillRequestAuditQuestions processes pending rows newest first.
// A zero cursor starts the scan or indicates completion.
func BackfillRequestAuditQuestions(ctx context.Context, beforeID int64, limit int) (int64, error) {
	if limit <= 0 {
		return 0, nil
	}
	db := requestAuditDB().WithContext(ctx)
	query := db.Model(&RequestAudit{}).Select("id, route_path, request_payload").
		Where("question_text_preview IS NULL").Order("id DESC").Limit(limit)
	if beforeID != 0 {
		query = query.Where("id < ?", beforeID)
	}
	rows, err := query.Rows()
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	type update struct {
		id      int64
		preview string
	}
	var updates []update
	for rows.Next() {
		var audit RequestAudit
		var path, raw sql.NullString
		if err := rows.Scan(&audit.ID, &path, &raw); err != nil {
			return 0, err
		}
		audit.RoutePath = path.String
		// A corrupt legacy capture has no readable question. Do not block the
		// rest of the table or retry that same row on every startup.
		var preview string
		if audit.RequestPayload.Scan(raw.String) == nil {
			preview = auditQuestionPreview(audit.QuestionText())
		}
		updates = append(updates, update{audit.ID, strings.Clone(preview)})
	}
	if err := rows.Err(); err != nil || len(updates) == 0 {
		return 0, err
	}
	// Release the reader before starting a write transaction (SQLite).
	if err := rows.Close(); err != nil {
		return 0, err
	}
	err = db.Transaction(func(tx *gorm.DB) error {
		for _, u := range updates {
			if err := tx.Model(&RequestAudit{}).Where("id = ? AND question_text_preview IS NULL", u.id).
				UpdateColumn("question_text_preview", u.preview).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil || len(updates) < limit {
		return 0, err
	}
	return updates[len(updates)-1].id, nil
}

func CountOldRequestAudits(ctx context.Context, targetTimestamp int64) (int64, error) {
	var total int64
	if err := requestAuditDB().WithContext(ctx).
		Model(&RequestAudit{}).
		Where("created_at < ?", targetTimestamp).
		Count(&total).Error; err != nil {
		return 0, err
	}
	return total, nil
}

func DeleteOldRequestAuditBatch(ctx context.Context, targetTimestamp int64, batchSize int) (int64, error) {
	if batchSize <= 0 {
		batchSize = 1000
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}

	var ids []int64
	if err := requestAuditDB().WithContext(ctx).
		Model(&RequestAudit{}).
		Where("created_at < ?", targetTimestamp).
		Order("id asc").
		Limit(batchSize).
		Pluck("id", &ids).Error; err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, nil
	}

	result := requestAuditDB().WithContext(ctx).Delete(&RequestAudit{}, ids)
	if result.Error != nil {
		return 0, result.Error
	}
	return result.RowsAffected, nil
}

func DeleteOldRequestAudits(ctx context.Context, targetTimestamp int64, batchSize int) (int64, error) {
	var total int64
	if batchSize <= 0 {
		batchSize = 1000
	}
	for {
		rowsAffected, err := DeleteOldRequestAuditBatch(ctx, targetTimestamp, batchSize)
		if err != nil {
			return total, err
		}
		total += rowsAffected
		if rowsAffected == 0 {
			return total, nil
		}
	}
}

func ExtractAggregatedTextFromResponsePayload(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	if ojson.Get(raw, "body_kind").Str == "websocket" {
		if text := ojson.Get(raw, "aggregated_text").Str; text != "" {
			return text
		}
		// Older WS captures kept both the original text and a decoded body,
		// but left tool-only answers empty. Read each frame exactly once.
		return replayResponsesWSAnswer(ojson.Get(raw, "frames"))
	}
	value, err := common.DecodeJsonValue(strings.NewReader(raw))
	payload, ok := value.(map[string]any)
	if err != nil || !ok {
		return ""
	}
	return ExtractAggregatedTextFromAuditPayload(payload)
}

func AttachRequestAuditAggregatedTextPreview(payload map[string]any) {
	if len(payload) == 0 {
		return
	}
	// A live recorder has already examined every frame, including ones
	// beyond the capture limit. Avoid serializing empty turns a second time.
	if payload["body_kind"] == "websocket" && payload["aggregated_text"] == "" {
		return
	}
	preview := buildRequestAuditTextPreview(ExtractAggregatedTextFromAuditPayload(payload))
	if preview == "" {
		return
	}
	payload[RequestAuditAggregatedTextPreviewKey] = preview
}

func SetRequestAuditAggregatedTextPreview(audit *RequestAudit, payload map[string]any) {
	if audit == nil {
		return
	}
	AttachRequestAuditAggregatedTextPreview(payload)
	preview, _ := payload[RequestAuditAggregatedTextPreviewKey].(string)
	audit.AggregatedTextPreview = &preview
}

func SetRequestAuditAggregatedTextPreviewFromStoredPayload(audit *RequestAudit) {
	if audit == nil || audit.AggregatedTextPreview != nil {
		return
	}
	preview := extractRequestAuditAggregatedTextPreview(string(audit.ResponsePayload), "")
	audit.AggregatedTextPreview = &preview
}

func buildRequestAuditTextPreview(text string) string {
	runeCount := 0
	for byteIndex := range text {
		if runeCount == requestAuditTextPreviewRuneLimit {
			return text[:byteIndex] + "..."
		}
		runeCount++
	}
	return text
}

func extractRequestAuditAggregatedTextPreview(raw, cached string) string {
	if cached == "" {
		stored := gjson.Get(raw, RequestAuditAggregatedTextPreviewKey)
		if stored.Type == gjson.String {
			cached = buildRequestAuditTextPreview(stored.Str)
		}
	}
	if cached != "" {
		if !hasLegacyReasoningSummaryPrefix(cached) {
			return cached
		}
		switch gjson.Get(raw, "body_kind").Str {
		case "event_stream", "json":
			if !gjson.Get(raw, "body_text").Exists() && !gjson.Get(raw, "body_json").Exists() {
				return cached
			}
		default:
			return cached
		}
	}
	preview := buildRequestAuditTextPreview(ExtractAggregatedTextFromResponsePayload(raw))
	if preview == "" && cached != "" && gjson.Get(raw, "body_truncated").Bool() {
		return cached
	}
	return preview
}

// Older Responses previews could begin with the requested reasoning summary
// verbosity, followed by a blank line or nothing when only deltas were saved.
func hasLegacyReasoningSummaryPrefix(preview string) bool {
	first, _, _ := strings.Cut(preview, "\n\n")
	return first == "detailed" || first == "concise" || first == "auto"
}

type RequestAuditPreview struct {
	Question string
	Answer   string
}

func GetRequestAuditPreviewsByRequestIDs(requestIDs []string) (map[string]RequestAuditPreview, error) {
	result := make(map[string]RequestAuditPreview)
	if len(requestIDs) == 0 {
		return result, nil
	}

	uniqueIDs := make([]string, 0, len(requestIDs))
	seen := make(map[string]struct{}, len(requestIDs))
	for _, requestID := range requestIDs {
		requestID = strings.TrimSpace(requestID)
		if requestID == "" {
			continue
		}
		if _, ok := seen[requestID]; ok {
			continue
		}
		seen[requestID] = struct{}{}
		uniqueIDs = append(uniqueIDs, requestID)
	}
	if len(uniqueIDs) == 0 {
		return result, nil
	}

	var audits []struct {
		RequestID             string  `gorm:"column:request_id"`
		RouteGroup            string  `gorm:"column:route_group"`
		QuestionTextPreview   string  `gorm:"column:question_text_preview"`
		AggregatedTextPreview *string `gorm:"column:aggregated_text_preview"`
	}
	if err := requestAuditDB().Model(&RequestAudit{}).
		Select("request_id, route_group, question_text_preview, aggregated_text_preview").
		Where("request_id IN ?", uniqueIDs).
		Find(&audits).Error; err != nil {
		return nil, err
	}

	legacyRequestIDs := make([]string, 0)
	for _, audit := range audits {
		preview := RequestAuditPreview{Question: audit.QuestionTextPreview}
		if audit.AggregatedTextPreview != nil {
			preview.Answer = *audit.AggregatedTextPreview
		}
		result[audit.RequestID] = preview
		if audit.AggregatedTextPreview == nil || hasLegacyReasoningSummaryPrefix(preview.Answer) ||
			(audit.RouteGroup == "responses_websocket" && preview.Answer == "") {
			legacyRequestIDs = append(legacyRequestIDs, audit.RequestID)
		}
	}
	if len(legacyRequestIDs) == 0 {
		return result, nil
	}

	// Tool-only turns can account for most of a page. Decode one legacy
	// payload at a time instead of retaining every uncompressed frame set.
	rows, err := requestAuditDB().Model(&RequestAudit{}).
		Select("request_id, response_payload").
		Where("request_id IN ?", legacyRequestIDs).
		Rows()
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var raw sql.NullString
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		// A damaged capture must not discard the stored question or the
		// other previews on this page. Database read errors still propagate.
		var payload RequestAuditPayload
		if payload.Scan(raw.String) != nil {
			continue
		}
		preview := result[id]
		preview.Answer = strings.Clone(extractRequestAuditAggregatedTextPreview(string(payload), preview.Answer))
		result[id] = preview
	}
	return result, rows.Err()
}

func GetRequestLogsByRequestID(requestID string) ([]*Log, error) {
	var logs []*Log
	err := LOG_DB.Model(&Log{}).Where("request_id = ?", requestID).Order("id asc").Find(&logs).Error
	if err != nil {
		return nil, err
	}
	return logs, nil
}

func IsRequestAuditNotFound(err error) bool {
	return errors.Is(err, gorm.ErrRecordNotFound)
}
