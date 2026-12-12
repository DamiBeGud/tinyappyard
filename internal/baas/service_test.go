package baas

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

func testService(t *testing.T) (*Service, string, string) {
	t.Helper()
	app := pocketbase.NewWithConfig(pocketbase.Config{DefaultDataDir: t.TempDir()})
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.ResetBootstrapState() })
	if err := app.RunAllMigrations(); err != nil {
		t.Fatal(err)
	}
	col := core.NewBaseCollection("yard_apps")
	col.Fields.Add(&core.BoolField{Name: "enabled"}, &core.BoolField{Name: "deleted"})
	if err := app.Save(col); err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 2)
	for i := range ids {
		record := core.NewRecord(col)
		record.Set("enabled", true)
		if err := app.Save(record); err != nil {
			t.Fatal(err)
		}
		ids[i] = record.Id
	}
	return New(app), ids[0], ids[1]
}

func call(t *testing.T, s *Service, id, method, path, body string, status int) *httptest.ResponseRecorder {
	t.Helper()
	out := httptest.NewRecorder()
	s.ServeApp(out, httptest.NewRequest(method, apiPrefix+path, strings.NewReader(body)), id)
	if out.Code != status {
		t.Fatalf("%s %s = %d, want %d: %s", method, path, out.Code, status, out.Body)
	}
	return out
}

func decode[T any](t *testing.T, recorder *httptest.ResponseRecorder) T {
	t.Helper()
	var result T
	if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestKeyValueScopeAndJSON(t *testing.T) {
	s, a, b := testService(t)
	for _, value := range []string{`null`, `""`, `false`, `123456789123456789123456789`, `"true"`, `[]`, `{}`} {
		body := fmt.Sprintf(`{"value":%s}`, value)
		call(t, s, a, "PUT", "kv/shared%20key", body, http.StatusOK)
		got := decode[kvItem](t, call(t, s, a, "GET", "kv/shared%20key", "", http.StatusOK))
		if string(got.Value) != value || got.Key != "shared key" {
			t.Fatalf("got %+v, want %s", got, value)
		}
	}
	call(t, s, b, "GET", "kv/shared%20key", "", http.StatusNotFound)
	call(t, s, b, "DELETE", "kv/shared%20key", "", http.StatusNotFound)
	call(t, s, b, "PUT", "kv/shared%20key", `{"value":"app b"}`, http.StatusOK)
	call(t, s, a, "DELETE", "kv/shared%20key", "", http.StatusNoContent)
	got := decode[kvItem](t, call(t, s, b, "GET", "kv/shared%20key", "", http.StatusOK))
	if string(got.Value) != `"app b"` {
		t.Fatalf("unexpected value: %s", got.Value)
	}
}

func TestDocumentScopeFilterAndSort(t *testing.T) {
	s, a, b := testService(t)
	first := decode[document](t, call(t, s, a, "POST", "collections/tasks", `{"done":true,"title":"b","rank":1}`, http.StatusCreated))
	second := decode[document](t, call(t, s, a, "POST", "collections/tasks", `{"done":true,"title":"a","rank":2}`, http.StatusCreated))
	call(t, s, a, "POST", "collections/tasks", `{"done":1,"title":"numeric","rank":9}`, http.StatusCreated)
	call(t, s, b, "POST", "collections/tasks", `{"done":true,"title":"other app","rank":99}`, http.StatusCreated)
	path := "collections/tasks?filter=" + url.QueryEscape(`{"done":true}`) + "&sort=-data.rank&perPage=1"
	type list struct {
		Items []document `json:"items"`
	}
	for i, want := range []string{second.ID, first.ID, ""} {
		got := decode[list](t, call(t, s, a, "GET", fmt.Sprintf("%s&page=%d", path, i+1), "", http.StatusOK))
		if want == "" && len(got.Items) != 0 || want != "" && (len(got.Items) != 1 || got.Items[0].ID != want) {
			t.Fatalf("page %d: got %+v, want %s", i+1, got.Items, want)
		}
	}
	itemPath := "collections/tasks/" + first.ID
	call(t, s, b, "GET", itemPath, "", http.StatusNotFound)
	call(t, s, b, "PATCH", itemPath, `{"done":false}`, http.StatusNotFound)
	call(t, s, a, "GET", "collections/other/"+first.ID, "", http.StatusNotFound)
	patched := decode[document](t, call(t, s, a, "PATCH", itemPath, `{"done":null}`, http.StatusOK))
	if string(patched.Data) != `{"done":null,"rank":1,"title":"b"}` {
		t.Fatalf("unexpected merge: %s", patched.Data)
	}
	got := decode[struct{ Items []string }](t, call(t, s, a, "GET", "collections", "", http.StatusOK))
	if len(got.Items) != 1 || got.Items[0] != "tasks" {
		t.Fatalf("unexpected collections: %v", got.Items)
	}
	call(t, s, a, "DELETE", itemPath, "", http.StatusNoContent)
}

func uploadTestFile(t *testing.T, s *Service, id string) fileItem {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	file, err := writer.CreateFormFile("file", "sample.html")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = file.Write([]byte("<title>sample</title>"))
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest("POST", apiPrefix+"files", &body)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	out := httptest.NewRecorder()
	s.ServeApp(out, request, id)
	if out.Code != http.StatusCreated {
		t.Fatalf("upload = %d: %s", out.Code, out.Body)
	}
	return decode[fileItem](t, out)
}

func TestProtectedFilesAndPortableTransfer(t *testing.T) {
	s, a, b := testService(t)
	file := uploadTestFile(t, s, a)
	path := "files/" + file.ID
	download := call(t, s, a, "GET", path, "", http.StatusOK)
	if download.Body.String() != "<title>sample</title>" || download.Header().Get("Content-Type") != "application/octet-stream" ||
		!strings.HasPrefix(download.Header().Get("Content-Disposition"), "attachment;") {
		t.Fatalf("unexpected download: %v %s", download.Header(), download.Body)
	}
	call(t, s, b, "GET", path, "", http.StatusNotFound)
	call(t, s, b, "DELETE", path, "", http.StatusNotFound)
	call(t, s, a, "PUT", "kv/state", `{"value":"<hey>"}`, http.StatusOK)
	original := decode[document](t, call(t, s, a, "POST", "collections/tasks", `{"done":true}`, http.StatusCreated))
	spy, err := s.Explore(a)
	if err != nil || bytes.Contains(spy, []byte(`"bytes"`)) {
		t.Fatalf("unexpected explorer result: %s %v", spy, err)
	}
	exported, err := s.Export(a)
	if err != nil {
		t.Fatal(err)
	}
	err = s.app.RunInTransaction(func(tx core.App) error {
		return s.Import(tx, b, exported)
	})
	if err != nil {
		t.Fatal(err)
	}
	if imported := decode[document](t, call(t, s, b, "GET", "collections/tasks/"+original.ID, "", http.StatusOK)); imported.Created != original.Created {
		t.Fatalf("import did not preserve original document time: got %+v want %+v", imported, original)
	}
	restored, err := s.Export(b)
	if err != nil || !bytes.Equal(exported, restored) {
		t.Fatalf("exports differ after import: %s vs %s (%v)", exported, restored, err)
	}
	call(t, s, b, "DELETE", path, "", http.StatusNoContent)
	call(t, s, a, "GET", path, "", http.StatusOK)
	err = s.app.RunInTransaction(func(tx core.App) error { return s.Delete(tx, a) })
	if err != nil {
		t.Fatal(err)
	}
	call(t, s, a, "GET", path, "", http.StatusNotFound)
}
