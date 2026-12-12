package baas

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

const apiPrefix = "/_platform/v1/"

type apiError struct {
	status  int
	code    string
	message string
}

func (e apiError) Error() string { return e.message }

var (
	badPath     = apiError{400, "invalid_path", "Invalid resource name or ID"}
	notFound    = apiError{404, "not_found", "Resource not found"}
	wrongMethod = apiError{405, "method_not_allowed", "Method not allowed"}
	badJSON     = apiError{400, "invalid_json", "Expected a JSON body in the required format"}
	tooLarge    = apiError{413, "too_large", "Request exceeds the resource size limit"}
	badFilter   = apiError{400, "invalid_filter", "Filter must be a JSON object with up to 10 scalar comparisons"}
	badSort     = apiError{400, "invalid_sort", "Sort must be id, created, updated, or data.<field>, optionally prefixed by -"}
)

func (s *Service) ServeApp(w http.ResponseWriter, r *http.Request, appID string) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if err := s.dispatch(w, r, appID); err != nil {
		var problem apiError
		switch {
		case errors.As(err, &problem):
		case missing(err):
			problem = notFound
		case errors.Is(err, errQuota):
			problem = apiError{409, "quota_exceeded", errQuota.Error()}
		default:
			s.app.Logger().Error("App data request failed", "app", appID, "error", err)
			problem = apiError{500, "internal_error", "App data operation failed"}
		}
		writeJSON(w, problem.status, map[string]any{"error": map[string]string{
			"code": problem.code, "message": problem.message,
		}})
	}
}

func (s *Service) dispatch(w http.ResponseWriter, r *http.Request, appID string) error {
	path, ok := strings.CutPrefix(r.URL.EscapedPath(), apiPrefix)
	if !ok {
		return notFound
	}
	parts := strings.Split(path, "/")
	parts, err := decodeParts(parts)
	if err != nil {
		return err
	}
	switch parts[0] {
	case "kv":
		if len(parts) <= 2 {
			return s.kv(w, r, appID, parts[1:])
		}
	case "collections":
		if len(parts) <= 3 {
			return s.documents(w, r, appID, parts[1:])
		}
	case "files":
		if len(parts) <= 2 {
			return s.files(w, r, appID, parts[1:])
		}
	}
	return notFound
}

func decodeParts(parts []string) ([]string, error) {
	for index, segment := range parts {
		part, err := url.PathUnescape(segment)
		if err != nil || !validName(part) {
			return nil, badPath
		}
		parts[index] = part
	}
	return parts, nil
}

func validName(name string) bool {
	return name != "" && name != "." && name != ".." && utf8.ValidString(name) &&
		len(name) <= 128 && !strings.ContainsAny(name, "/\\") &&
		strings.TrimSpace(name) == name && strings.IndexFunc(name, unicode.IsControl) == -1
}

func validID(id string) bool {
	if len(id) != 32 || strings.ToLower(id) != id {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

func writeJSON(w http.ResponseWriter, status int, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(data)
	return nil
}

func readJSON(w http.ResponseWriter, r *http.Request) (json.RawMessage, error) {
	const overhead = 1024
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxJSON+overhead))
	var sizeErr *http.MaxBytesError
	if errors.As(err, &sizeErr) {
		return nil, tooLarge
	}
	if err != nil || !json.Valid(data) {
		return nil, badJSON
	}
	return bytes.TrimSpace(data), nil
}

func object(data json.RawMessage) (map[string]json.RawMessage, error) {
	if len(data) == 0 || data[0] != '{' {
		return nil, badJSON
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, badJSON
	}
	return fields, nil
}

type page struct {
	Page    int `json:"page"`
	PerPage int `json:"perPage"`
}

func pagination(r *http.Request) (page, error) {
	values := r.URL.Query()
	p := page{Page: 1, PerPage: 50}
	for _, param := range []struct {
		name   string
		target *int
		max    int
	}{{"page", &p.Page, 100000}, {"perPage", &p.PerPage, 100}} {
		if values.Has(param.name) {
			n, err := strconv.Atoi(values.Get(param.name))
			if err != nil || n < 1 || n > param.max {
				return p, apiError{400, "invalid_pagination", fmt.Sprintf("%s must be between 1 and %d", param.name, param.max)}
			}
			*param.target = n
		}
	}
	return p, nil
}

func (p page) apply(query *dbx.SelectQuery) *dbx.SelectQuery {
	return query.Limit(int64(p.PerPage)).Offset(int64((p.Page - 1) * p.PerPage))
}

func respondPage[T any](w http.ResponseWriter, p page, items []T) error {
	if items == nil {
		items = []T{}
	}
	return writeJSON(w, 200, struct {
		page
		Items []T `json:"items"`
	}{p, items})
}

func listRecords[T any](w http.ResponseWriter, r *http.Request, query *dbx.SelectQuery, convert func(*core.Record) T) error {
	p, err := pagination(r)
	if err != nil {
		return err
	}
	var records []*core.Record
	if err := p.apply(query).All(&records); err != nil {
		return err
	}
	items := make([]T, 0, len(records))
	for _, record := range records {
		items = append(items, convert(record))
	}
	return respondPage(w, p, items)
}

func (s *Service) mutate(appID string, action func(core.App) error) error {
	return s.app.RunInTransaction(func(tx core.App) error {
		app, err := tx.FindRecordById("yard_apps", appID)
		if err != nil {
			return err
		}
		if app.GetBool("deleted") || !app.GetBool("enabled") {
			return notFound
		}
		return action(tx)
	})
}

func (s *Service) remove(w http.ResponseWriter, table, appID string, fields dbx.HashExp) error {
	err := s.mutate(appID, func(tx core.App) error {
		record, err := find(tx, table, appID, fields)
		if err != nil {
			return err
		}
		return tx.Delete(record)
	})
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func allowed(w http.ResponseWriter, methods string) error {
	w.Header().Set("Allow", methods)
	return wrongMethod
}
