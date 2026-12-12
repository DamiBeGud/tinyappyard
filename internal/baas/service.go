// Package baas stores and serves data for one verified application at a time.
package baas

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/migrations"
)

const (
	kvTable     = "application_key_values"
	docTable    = "application_documents"
	fileTable   = "application_files"
	maxJSON     = 64 << 10
	maxFile     = 16 << 20
	maxTransfer = 64 << 20
)

func init() {
	migrations.Register(func(app core.App) error {
		kv := collection(kvTable, &core.TextField{Name: "key", Required: true, Max: 128},
			&core.JSONField{Name: "value", MaxSize: maxJSON + 32})
		kv.AddIndex("idx_yard_kv_scope", true, "app_id, key", "")

		docs := collection(docTable, newIDField(), &core.TextField{Name: "bucket", Required: true, Max: 128},
			&core.JSONField{Name: "data", MaxSize: maxJSON})
		docs.AddIndex("idx_yard_doc_resource", true, "app_id, resource_id", "")
		docs.AddIndex("idx_yard_doc_bucket", false, "app_id, bucket", "")

		files := collection(fileTable, newIDField(),
			&core.TextField{Name: "original_name", Required: true, Max: 255},
			&core.TextField{Name: "content_type", Required: true, Max: 128},
			&core.NumberField{Name: "size", OnlyInt: true},
			&core.FileField{Name: "file", MaxSize: maxFile, MaxSelect: 1, Protected: true, Required: true})
		files.AddIndex("idx_yard_file_resource", true, "app_id, resource_id", "")

		for _, model := range []*core.Collection{kv, docs, files} {
			if err := app.Save(model); err != nil {
				return err
			}
		}
		return nil
	}, func(app core.App) error {
		for _, name := range []string{fileTable, docTable, kvTable} {
			model, err := app.FindCollectionByNameOrId(name)
			if err != nil {
				return err
			}
			if err := app.Delete(model); err != nil {
				return err
			}
		}
		return nil
	}, "1780000001_baas.go")
}

func collection(name string, fields ...core.Field) *core.Collection {
	model := core.NewBaseCollection(name)
	model.Fields.Add(&core.TextField{Name: "app_id", Required: true, Max: 128},
		&core.AutodateField{Name: "created", OnCreate: true},
		&core.AutodateField{Name: "updated", OnCreate: true, OnUpdate: true})
	model.Fields.Add(fields...)
	return model
}

func newIDField() core.Field {
	return &core.TextField{Name: "resource_id", Required: true, Min: 32, Max: 32}
}

type Service struct {
	app core.App
}

func New(app core.App) *Service {
	return &Service{app: app}
}

func createRecord(app core.App, table, appID string) (*core.Record, error) {
	col, err := app.FindCollectionByNameOrId(table)
	if err != nil {
		return nil, err
	}
	record := core.NewRecord(col)
	record.Set("app_id", appID)
	if table != kvTable {
		var id [16]byte
		if _, err := rand.Read(id[:]); err != nil {
			return nil, err
		}
		record.Set("resource_id", hex.EncodeToString(id[:]))
	}
	return record, nil
}

func scoped(app core.App, table, appID string) *dbx.SelectQuery {
	return app.RecordQuery(table).Where(dbx.HashExp{"app_id": appID})
}

func find(app core.App, table, appID string, fields dbx.HashExp) (*core.Record, error) {
	var record core.Record
	err := scoped(app, table, appID).AndWhere(fields).Limit(1).One(&record)
	return &record, err
}

type kvItem struct {
	Key   string          `json:"key"`
	Value json.RawMessage `json:"value"`
}

func keyValue(record *core.Record) kvItem {
	var entry struct {
		Value json.RawMessage `json:"value"`
	}
	_ = record.UnmarshalJSONField("value", &entry)
	return kvItem{Key: record.GetString("key"), Value: entry.Value}
}

func setKeyValue(record *core.Record, key string, value json.RawMessage) {
	record.Set("key", key)
	// Storing an object avoids SQLite numeric affinity rounding scalar values.
	wrapped := append([]byte(`{"value":`), value...)
	wrapped = append(wrapped, '}')
	record.Set("value", wrapped)
}

type document struct {
	ID      string          `json:"id"`
	Data    json.RawMessage `json:"data"`
	Created string          `json:"created"`
	Updated string          `json:"updated"`
}

func doc(record *core.Record) document {
	return document{ID: record.GetString("resource_id"), Data: json.RawMessage(record.GetString("data")),
		Created: record.GetString("created"), Updated: record.GetString("updated")}
}

type fileItem struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	ContentType string `json:"contentType"`
	Size        int64  `json:"size"`
	Created     string `json:"created"`
}

func fileMetadata(record *core.Record) fileItem {
	return fileItem{ID: record.GetString("resource_id"), Name: record.GetString("original_name"),
		ContentType: record.GetString("content_type"), Size: record.GetInt64("size"), Created: record.GetString("created")}
}

var errQuota = errors.New("application storage quota exceeded")

// checkQuota runs inside the same write transaction as the change.
func checkQuota(app core.App, appID string) error {
	var quota struct {
		Bytes   int64 `db:"bytes"`
		Records int64 `db:"records"`
	}
	err := app.DB().NewQuery(`SELECT SUM(bytes) AS bytes, SUM(records) AS records FROM (
		SELECT COALESCE(SUM(length(CAST(value AS BLOB))), 0) AS bytes, COUNT(*) AS records FROM application_key_values WHERE app_id={:app}
		UNION ALL SELECT COALESCE(SUM(length(CAST(data AS BLOB))), 0), COUNT(*) FROM application_documents WHERE app_id={:app}
		UNION ALL SELECT COALESCE(SUM(size), 0), COUNT(*) FROM application_files WHERE app_id={:app}
	)`).Bind(dbx.Params{"app": appID}).One(&quota)
	if err != nil {
		return fmt.Errorf("check data quota: %w", err)
	}
	if quota.Bytes > 32<<20 || quota.Records > 10000 {
		return errQuota
	}
	return nil
}

func missing(err error) bool {
	return errors.Is(err, sql.ErrNoRows)
}
