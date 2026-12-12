package baas

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

func (s *Service) kv(w http.ResponseWriter, r *http.Request, appID string, parts []string) error {
	if len(parts) == 0 {
		if r.Method != http.MethodGet {
			return allowed(w, "GET")
		}
		return listRecords(w, r, scoped(s.app, kvTable, appID).OrderBy("key"), keyValue)
	}
	key := parts[0]
	fields := dbx.HashExp{"key": key}
	switch r.Method {
	case http.MethodGet:
		record, err := find(s.app, kvTable, appID, fields)
		if err != nil {
			return err
		}
		return writeJSON(w, http.StatusOK, keyValue(record))
	case http.MethodDelete:
		return s.remove(w, kvTable, appID, fields)
	case http.MethodPut:
		body, err := readJSON(w, r)
		if err != nil {
			return err
		}
		values, err := object(body)
		if err != nil || len(values) != 1 || values["value"] == nil {
			return badJSON
		}
		value := values["value"]
		if len(value) > maxJSON {
			return tooLarge
		}
		var record *core.Record
		if err := s.mutate(appID, func(tx core.App) error {
			record, err = find(tx, kvTable, appID, fields)
			if missing(err) {
				record, err = createRecord(tx, kvTable, appID)
			}
			if err != nil {
				return err
			}
			setKeyValue(record, key, value)
			if err := tx.Save(record); err != nil {
				return err
			}
			return checkQuota(tx, appID)
		}); err != nil {
			return err
		}
		return writeJSON(w, http.StatusOK, keyValue(record))
	default:
		return allowed(w, "GET, PUT, DELETE")
	}
}

func (s *Service) documents(w http.ResponseWriter, r *http.Request, appID string, parts []string) error {
	if len(parts) == 0 {
		if r.Method != http.MethodGet {
			return allowed(w, "GET")
		}
		p, err := pagination(r)
		if err != nil {
			return err
		}
		var items []struct {
			Bucket string `db:"bucket"`
		}
		if err := p.apply(scoped(s.app, docTable, appID).Select("bucket").Distinct(true).OrderBy("bucket")).All(&items); err != nil {
			return err
		}
		names := make([]string, 0, len(items))
		for _, item := range items {
			names = append(names, item.Bucket)
		}
		return respondPage(w, p, names)
	}

	bucket := parts[0]
	fields := dbx.HashExp{"bucket": bucket}
	if len(parts) == 1 {
		switch r.Method {
		case http.MethodGet:
			query := scoped(s.app, docTable, appID).AndWhere(fields)
			if err := applyDocQuery(query, r); err != nil {
				return err
			}
			return listRecords(w, r, query, doc)
		case http.MethodPost:
			return s.saveDocument(w, r, appID, fields)
		default:
			return allowed(w, "GET, POST")
		}
	}
	if !validID(parts[1]) {
		return badPath
	}
	fields["resource_id"] = parts[1]
	switch r.Method {
	case http.MethodGet:
		record, err := find(s.app, docTable, appID, fields)
		if err != nil {
			return err
		}
		return writeJSON(w, http.StatusOK, doc(record))
	case http.MethodPatch:
		return s.saveDocument(w, r, appID, fields)
	case http.MethodDelete:
		return s.remove(w, docTable, appID, fields)
	default:
		return allowed(w, "GET, PATCH, DELETE")
	}
}

func applyDocQuery(query *dbx.SelectQuery, r *http.Request) error {
	params := r.URL.Query()
	if params.Has("filter") {
		filter := bytes.TrimSpace([]byte(params.Get("filter")))
		if len(filter) > 4096 {
			return badFilter
		}
		fields, err := object(filter)
		if err != nil || len(fields) > 10 {
			return badFilter
		}
		index := 0
		for field, value := range fields {
			if len(field) > 128 || len(value) == 0 || value[0] == '{' || value[0] == '[' {
				return badFilter
			}
			keyParam := fmt.Sprintf("filter_key_%d", index)
			valueParam := fmt.Sprintf("filter_value_%d", index)
			// JSON types distinguish booleans from integers and null from missing keys.
			expression := fmt.Sprintf(`EXISTS (SELECT 1 FROM json_each(data) AS property, json_each({:%s}) AS comparison
				WHERE property.key = {:%s} AND property.atom IS comparison.atom
				AND (property.type = comparison.type OR
					(property.type IN ('integer','real') AND comparison.type IN ('integer','real'))))`, valueParam, keyParam)
			query.AndWhere(dbx.NewExp(expression, dbx.Params{keyParam: field, valueParam: string(value)}))
			index++
		}
	}
	sort := params.Get("sort")
	if sort == "" {
		sort = "created"
	}
	field, descending := strings.CutPrefix(sort, "-")
	direction := " ASC"
	if descending {
		direction = " DESC"
	}
	switch field {
	case "id":
		query.OrderBy("resource_id" + direction)
	case "created", "updated":
		query.OrderBy(field+direction, "resource_id")
	default:
		name, ok := strings.CutPrefix(field, "data.")
		if !ok || len(name) == 0 || len(name) > 128 {
			return badSort
		}
		query.AndBind(dbx.Params{"sort_field": name})
		query.OrderBy("(SELECT property.atom FROM json_each(data) AS property WHERE property.key = {:sort_field} LIMIT 1)"+direction, "resource_id")
	}
	return nil
}

func (s *Service) saveDocument(w http.ResponseWriter, r *http.Request, appID string, fields dbx.HashExp) error {
	body, err := readJSON(w, r)
	if err != nil {
		return err
	}
	incoming, err := object(body)
	if err != nil {
		return err
	}
	var record *core.Record
	create := r.Method == http.MethodPost
	if err := s.mutate(appID, func(tx core.App) error {
		if create {
			record, err = createRecord(tx, docTable, appID)
			if err != nil {
				return err
			}
			record.Set("bucket", fields["bucket"])
		} else {
			record, err = find(tx, docTable, appID, fields)
			if err != nil {
				return err
			}
			existing, err := object(json.RawMessage(record.GetString("data")))
			if err != nil {
				return err
			}
			for key, value := range incoming {
				existing[key] = value
			}
			incoming = existing
		}
		body, err = json.Marshal(incoming)
		if err != nil {
			return err
		}
		if len(body) > maxJSON {
			return tooLarge
		}
		record.Set("data", body)
		if err := tx.Save(record); err != nil {
			return err
		}
		return checkQuota(tx, appID)
	}); err != nil {
		return err
	}
	status := http.StatusOK
	if create {
		status = http.StatusCreated
	}
	return writeJSON(w, status, doc(record))
}
