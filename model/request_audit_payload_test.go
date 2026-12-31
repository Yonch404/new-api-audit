package model

import (
	"database/sql"
	"database/sql/driver"
	"encoding/base64"
	"path/filepath"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/migrator"
)

func TestRequestAuditPayloadColumnMigration(t *testing.T) {
	for _, tc := range []struct {
		dialect gorm.Dialector
		want    string
	}{
		{mysql.New(mysql.Config{SkipInitializeWithVersion: true}), "LONGTEXT"},
		{postgres.Open(""), "TEXT"},
		{sqlite.Open(":memory:"), "TEXT"},
	} {
		t.Run(tc.dialect.Name(), func(t *testing.T) {
			recorder := &migrationSQLRecorder{}
			db, err := gorm.Open(tc.dialect, &gorm.Config{DryRun: true, DisableAutomaticPing: true, Logger: recorder})
			require.NoError(t, err)
			sqlDB, err := db.DB()
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
			stmt := &gorm.Statement{DB: db}
			require.NoError(t, stmt.Parse(&RequestAudit{}))
			for _, name := range []string{"request_payload", "response_payload", "trace_payload"} {
				field := stmt.Schema.LookUpField(name)
				require.NotNil(t, field)
				assert.Equal(t, tc.want, strings.ToUpper(db.Migrator().FullDataTypeOf(field).SQL))
				if tc.dialect.Name() != "mysql" {
					continue
				}
				// Exercise the schema comparison AutoMigrate uses for existing
				// columns, including restart with an already upgraded table.
				for _, storedType := range []string{"text", "mediumtext", "longtext"} {
					column := migrator.ColumnType{
						SQLColumnType: &sql.ColumnType{},
						NameValue:     sql.NullString{String: name, Valid: true},
						DataTypeValue: sql.NullString{String: storedType, Valid: true},
						NullableValue: sql.NullBool{Bool: true, Valid: true},
					}
					recorder.reset()
					require.NoError(t, db.Migrator().MigrateColumn(&RequestAudit{}, field, column))
					if storedType == "longtext" {
						assert.Empty(t, recorder.schemaMutations())
					} else {
						require.Len(t, recorder.schemaMutations(), 1)
						assert.Equal(t, "ALTER TABLE `request_audits` MODIFY COLUMN `"+name+"` LONGTEXT", recorder.schemaMutations()[0])
					}
				}
			}
		})
	}
}

func TestRequestAuditPayloadValueKeepsSmallPayloadPlaintext(t *testing.T) {
	payload := RequestAuditPayload(`{"model":"client-model"}`)

	stored, err := payload.Value()

	require.NoError(t, err)
	assert.Equal(t, driver.Value(string(payload)), stored)
}

func TestRequestAuditPayloadCompressedRoundTrip(t *testing.T) {
	payload := RequestAuditPayload(`{"body_text":"` + strings.Repeat("long audit response ", 4096) + `"}`)

	stored, err := payload.Value()
	require.NoError(t, err)
	storedText, ok := stored.(string)
	require.True(t, ok)
	require.True(t, strings.HasPrefix(storedText, requestAuditPayloadCompressionPrefix))
	require.Less(t, len(storedText), len(payload))

	var decoded RequestAuditPayload
	require.NoError(t, decoded.Scan(storedText))
	assert.Equal(t, payload, decoded)
}

func TestRequestAuditPayloadScanReadsLegacyPlaintext(t *testing.T) {
	legacy := `{"body_kind":"json","body_json":{"model":"legacy"}}`
	var payload RequestAuditPayload

	require.NoError(t, payload.Scan([]byte(legacy)))
	assert.Equal(t, RequestAuditPayload(legacy), payload)
}

func TestRequestAuditPayloadScanRejectsInvalidCompressedValue(t *testing.T) {
	var payload RequestAuditPayload

	err := payload.Scan(requestAuditPayloadCompressionPrefix + "not-base64")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "base64")
}

func TestRequestAuditPayloadScanRejectsCorruptZstdFrame(t *testing.T) {
	var payload RequestAuditPayload
	stored := requestAuditPayloadCompressionPrefix + base64.StdEncoding.EncodeToString([]byte("not-zstd"))

	err := payload.Scan(stored)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "decompress")
}

func TestRequestAuditPayloadGORMStoresCompressedAndReadsPlaintext(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&RequestAudit{}))

	original := RequestAuditPayload(`{"body_text":"` + strings.Repeat("compressible audit payload ", 4096) + `"}`)
	audit := &RequestAudit{RequestID: "req-zstd-round-trip", ResponsePayload: original}
	require.NoError(t, db.Create(audit).Error)

	var stored string
	require.NoError(t, db.Raw(
		"SELECT response_payload FROM request_audits WHERE request_id = ?",
		audit.RequestID,
	).Scan(&stored).Error)
	require.True(t, strings.HasPrefix(stored, requestAuditPayloadCompressionPrefix))

	var loaded RequestAudit
	require.NoError(t, db.Where("request_id = ?", audit.RequestID).First(&loaded).Error)
	assert.Equal(t, original, loaded.ResponsePayload)
}

func TestRequestAuditPreviewsUseStoredTextAndFallBackForLegacyAnswers(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&RequestAudit{}))
	previousLogDB := LOG_DB
	LOG_DB = db
	t.Cleanup(func() {
		LOG_DB = previousLogDB
	})

	storedPreview := "new record preview"
	question := "question with a damaged legacy answer"
	emptyPreview := ""
	stalePreview := "detailed"
	audits := []RequestAudit{
		{
			RequestID:             "req-preview",
			AggregatedTextPreview: &storedPreview,
			ResponsePayload:       RequestAuditPayload(requestAuditPayloadCompressionPrefix + "invalid"),
		},
		{
			RequestID:             "req-empty",
			AggregatedTextPreview: &emptyPreview,
			ResponsePayload:       RequestAuditPayload(requestAuditPayloadCompressionPrefix + "invalid"),
		},
		{
			RequestID:             "req-ws",
			RouteGroup:            "responses_websocket",
			AggregatedTextPreview: &emptyPreview,
			ResponsePayload: RequestAuditPayload(`{"body_kind":"websocket","aggregated_text":"","frames":[
				{"body":{"type":"response.output_item.done","item":{"type":"custom_tool_call","name":"exec","input":"get(1)"}}}
			]}`),
		},
		{
			RequestID:           "req-corrupt",
			QuestionTextPreview: &question,
			ResponsePayload:     RequestAuditPayload(requestAuditPayloadCompressionPrefix + "invalid"),
		},
		{
			RequestID: "req-legacy",
			ResponsePayload: RequestAuditPayload(`{
				"body_kind":"json",
				"body_json":{"choices":[{"message":{"content":"legacy full answer"}}]}
			}`),
		},
		{
			RequestID:             "req-responses",
			AggregatedTextPreview: &stalePreview,
			ResponsePayload: RequestAuditPayload(`{
				"_aggregated_text_preview":"detailed",
				"body_kind":"event_stream",
				"body_text":"data: {\"type\":\"response.created\",\"response\":{\"reasoning\":{\"summary\":\"detailed\"}}}\n\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"Recovered answer\"}\n\n"
			}`),
		},
	}
	require.NoError(t, db.Create(&audits).Error)

	previews, err := GetRequestAuditPreviewsByRequestIDs([]string{"req-preview", "req-empty", "req-ws", "req-corrupt", "req-legacy", "req-responses"})

	require.NoError(t, err)
	assert.Equal(t, "new record preview", previews["req-preview"].Answer)
	assert.Equal(t, "", previews["req-empty"].Answer)
	assert.Equal(t, "[exec]\nget(1)", previews["req-ws"].Answer)
	assert.Equal(t, RequestAuditPreview{Question: question}, previews["req-corrupt"])
	assert.Equal(t, "legacy full answer", previews["req-legacy"].Answer)
	assert.Equal(t, "Recovered answer", previews["req-responses"].Answer)
}

func TestRequestAuditQuestionBackfillResumesWithoutChangingOriginalRecords(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	oldDB, oldType := LOG_DB, common.LogDatabaseType()
	LOG_DB = db
	common.SetLogDatabaseType(common.DatabaseTypeSQLite)
	t.Cleanup(func() {
		LOG_DB = oldDB
		common.SetLogDatabaseType(oldType)
		require.NoError(t, sqlDB.Close())
	})
	require.NoError(t, migrateRequestAudits())
	question := strings.Repeat("🌏", 10000)
	answer, existing := "answer", "already stored"
	audits := []RequestAudit{
		{RequestID: "old", UpdatedAt: 100, RequestPayload: RequestAuditPayload(`{"body_json":{"input":"` + question + `"}}`), AggregatedTextPreview: &answer},
		{RequestID: "tool", RouteGroup: "responses_websocket", RequestPayload: `{"body_kind":"websocket","frames":[{"body":{"type":"response.create","input":[{"type":"function_call_output","output":"result"}]}}]}`},
		{RequestID: "bad", RequestPayload: RequestAuditPayload(requestAuditPayloadCompressionPrefix + "invalid")},
		{RequestID: "new", QuestionTextPreview: &existing, RequestPayload: `{"body_json":{"input":"do not overwrite"}}`},
	}
	require.NoError(t, db.Create(&audits).Error)
	next, err := BackfillRequestAuditQuestions(t.Context(), 0, 2)
	require.NoError(t, err)
	assert.Equal(t, audits[1].ID, next)
	for _, id := range []string{"tool", "bad"} {
		audit, err := GetRequestAuditOverviewByRequestID(id)
		require.NoError(t, err)
		require.NotNil(t, audit.QuestionTextPreview)
		assert.Empty(t, *audit.QuestionTextPreview)
	}
	pending, err := GetRequestAuditOverviewByRequestID("old")
	require.NoError(t, err)
	assert.Nil(t, pending.QuestionTextPreview)
	// A restart loses the cursor. NULL marks the remaining work.
	next, err = BackfillRequestAuditQuestions(t.Context(), 0, 2)
	require.NoError(t, err)
	assert.Zero(t, next)
	full, err := GetRequestAuditByRequestID("old")
	require.NoError(t, err)
	assert.Equal(t, question, full.QuestionText())
	assert.False(t, full.HasCompleteQuestionPreview())
	assert.Equal(t, audits[0].RequestPayload, full.RequestPayload)
	assert.Equal(t, int64(100), full.UpdatedAt)
	logs := []*Log{{RequestId: "old"}, {RequestId: "new"}, {RequestId: "unknown"}}
	hydrateLogAuditPreviews(logs)
	assert.Equal(t, strings.Repeat("🌏", 240)+"...", logs[0].QuestionText)
	assert.Equal(t, answer, logs[0].AggregatedText)
	assert.Equal(t, existing, logs[1].QuestionText)
	assert.True(t, logs[1].HasRequestAudit)
	assert.False(t, logs[2].HasRequestAudit)
}

func TestRequestAuditOverviewAndPayloadLoaderReadOnlySelectedLargeFields(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&RequestAudit{}))
	previousLogDB := LOG_DB
	LOG_DB = db
	t.Cleanup(func() {
		LOG_DB = previousLogDB
	})

	emptyPreview := ""
	audit := &RequestAudit{
		RequestID:             "req-selective-payload",
		AggregatedTextPreview: &emptyPreview,
		RequestPayload:        RequestAuditPayload(requestAuditPayloadCompressionPrefix + "invalid-request"),
		ResponsePayload:       RequestAuditPayload(requestAuditPayloadCompressionPrefix + "invalid-response"),
		TracePayload:          RequestAuditPayload(`{"trace":"selected"}`),
	}
	require.NoError(t, db.Create(audit).Error)

	overview, err := GetRequestAuditOverviewByRequestID(audit.RequestID)
	require.NoError(t, err)
	assert.Empty(t, overview.RequestPayload)
	assert.Empty(t, overview.ResponsePayload)
	assert.Empty(t, overview.TracePayload)

	require.NoError(t, LoadRequestAuditPayloads(overview, RequestAuditTracePayload))
	assert.Empty(t, overview.RequestPayload)
	assert.Empty(t, overview.ResponsePayload)
	assert.Equal(t, RequestAuditPayload(`{"trace":"selected"}`), overview.TracePayload)
}

func TestRequestAuditRoutesStorageAndLinkedLogsAcrossDatabases(t *testing.T) {
	primary, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "primary.db")), &gorm.Config{})
	require.NoError(t, err)
	logs, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "logs.db")), &gorm.Config{})
	require.NoError(t, err)
	oldDB, oldLogDB, oldType := DB, LOG_DB, common.LogDatabaseType()
	DB, LOG_DB = primary, logs
	t.Cleanup(func() {
		DB, LOG_DB = oldDB, oldLogDB
		common.SetLogDatabaseType(oldType)
		for _, db := range []*gorm.DB{primary, logs} {
			sqlDB, err := db.DB()
			require.NoError(t, err)
			require.NoError(t, sqlDB.Close())
		}
	})
	common.SetLogDatabaseType(common.DatabaseTypeClickHouse)
	require.NoError(t, migrateRequestAudits())
	assert.False(t, logs.Migrator().HasTable(&RequestAudit{}))
	require.NoError(t, logs.AutoMigrate(&Log{}))
	preview := "stored answer"
	audit := &RequestAudit{RequestID: "ws-storage", TaskID: "task", CreatedAt: 10, AggregatedTextPreview: &preview, ResponsePayload: RequestAuditPayload(`{"body_kind":"websocket","aggregated_text":"stored answer"}`)}
	require.NoError(t, UpsertRequestAudit(audit))
	require.NoError(t, logs.Create(&Log{RequestId: audit.RequestID, Quota: 7}).Error)
	overview, err := GetPreferredRequestAuditByTaskID("task")
	require.NoError(t, err)
	assert.Empty(t, overview.ResponsePayload)
	require.NoError(t, LoadRequestAuditPayloads(overview, RequestAuditResponsePayload))
	assert.Equal(t, audit.ResponsePayload, overview.ResponsePayload)
	previews, err := GetRequestAuditPreviewsByRequestIDs([]string{audit.RequestID})
	require.NoError(t, err)
	assert.Equal(t, preview, previews[audit.RequestID].Answer)
	linked, err := GetRequestLogsByRequestID(audit.RequestID)
	require.NoError(t, err)
	require.Len(t, linked, 1)
	assert.Equal(t, 7, linked[0].Quota)
	n, err := DeleteOldRequestAudits(t.Context(), 11, 1)
	require.NoError(t, err)
	assert.EqualValues(t, 1, n)
	_, err = GetRequestAuditByRequestID(audit.RequestID)
	require.ErrorIs(t, err, gorm.ErrRecordNotFound)
}
