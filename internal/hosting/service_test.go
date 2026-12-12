package hosting

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

func testHosting(t *testing.T) *Service {
	t.Helper()
	dir := t.TempDir()
	app := pocketbase.NewWithConfig(pocketbase.Config{DefaultDataDir: dir})
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.ResetBootstrapState() })
	if err := app.RunAllMigrations(); err != nil {
		t.Fatal(err)
	}
	s, err := New(app, dir)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func makeArchive(t *testing.T, entries map[string]string) *bytes.Reader {
	t.Helper()
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	for name, body := range entries {
		part, err := writer.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return bytes.NewReader(buffer.Bytes())
}

func stageArchive(t *testing.T, s *Service, a App, entries map[string]string) (App, error) {
	t.Helper()
	archive := makeArchive(t, entries)
	dir, err := os.MkdirTemp(s.stage, "test-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	reader, err := zip.NewReader(archive, archive.Size())
	if err != nil {
		return App{}, err
	}
	b := buildWriter{root: dir, names: make(map[string]bool)}
	if err := b.extract(reader.File, false); err != nil {
		return App{}, err
	}
	sum, err := b.checksum()
	if err != nil {
		return App{}, err
	}
	return s.saveBuild(a, dir, b.bytes, sum, nil)
}

func asset(t *testing.T, s *Service, slug, url string, code int, body string) {
	t.Helper()
	a, err := s.Lookup(slug)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "http://site.test"+url, nil)
	r.Header.Set("Accept", "text/html")
	response := httptest.NewRecorder()
	s.ServeAssets(response, r, a)
	if response.Code != code || (body != "" && response.Body.String() != body) {
		t.Fatalf("%s returned %d %q, want %d %q", url, response.Code, response.Body, code, body)
	}
}

func TestDeploymentActivationAndRollback(t *testing.T) {
	s := testHosting(t)
	a, err := stageArchive(t, s, App{Name: "Site", Slug: "site", Enabled: true, SPA: true}, map[string]string{
		"index.html": "old", "assets/main.js": "asset", "workers/sample.js": "worker",
	})
	if err != nil {
		t.Fatal(err)
	}
	asset(t, s, "site", "/assets/main.js", 200, "asset")
	asset(t, s, "site", "/bookmark/", 200, "old")
	asset(t, s, "site", "/absent.js", 404, "")
	asset(t, s, "site", "/workers/sample.js", 404, "")
	if script, err := s.WorkerScript(a.ID, "sample"); err != nil || string(script) != "worker" {
		t.Fatalf("worker script %q %v", script, err)
	}
	for _, name := range []string{"../outside", "a/../../outside", "/outside", `assets\..\outside`} {
		if _, err := stageArchive(t, s, App{ID: a.ID}, map[string]string{"index.html": "bad", name: "bad"}); err == nil {
			t.Fatalf("accepted unsafe path %q", name)
		}
		asset(t, s, "site", "/", 200, "old")
	}
	if _, err := stageArchive(t, s, App{ID: a.ID}, map[string]string{"something.html": "bad"}); err == nil {
		t.Fatal("accepted build without index")
	}
	asset(t, s, "site", "/", 200, "old")
	next, err := stageArchive(t, s, App{ID: a.ID}, map[string]string{"index.html": "new"})
	if err != nil {
		t.Fatal(err)
	}
	asset(t, s, "site", "/", 200, "new")
	if _, err := s.WorkerScript(a.ID, "sample"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("replacement build retained prior worker: %v", err)
	}
	if err := s.changeVersion(a.ID, a.ActiveVersion, false); err != nil {
		t.Fatal(err)
	}
	asset(t, s, "site", "/", 200, "old")
	if err := s.changeVersion(a.ID, a.ActiveVersion, true); err == nil {
		t.Fatal("deleted active version")
	}
	if err := s.changeVersion(a.ID, next.ActiveVersion, true); err != nil {
		t.Fatal(err)
	}
	if err := s.deleteApp(a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Lookup("site"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted app remains accessible: %v", err)
	}
	if _, err := stageArchive(t, s, App{Name: "Different", Slug: "site", Enabled: true}, map[string]string{"index.html": "reuse"}); !errors.Is(err, errSlug) {
		t.Fatalf("accepted reuse of a previously assigned hostname: %v", err)
	}
}

func TestPortableRoundTripAndFailedImport(t *testing.T) {
	s := testHosting(t)
	a, err := stageArchive(t, s, App{Name: "Site", Slug: "site", Enabled: true}, map[string]string{"index.html": "original", "workers/check.js": "portable worker"})
	if err != nil {
		t.Fatal(err)
	}
	fixture := json.RawMessage(`{"key":"value"}`)
	rejected := errors.New("data import rejected")
	s.SetDataTransfer(func(id string) (json.RawMessage, error) {
		if id != a.ID {
			t.Fatalf("wrong export scope %q", id)
		}
		return fixture, nil
	}, func(tx core.App, id string, data json.RawMessage) error {
		app, err := appRecord(tx, id)
		if err != nil || app.Id == a.ID || string(data) != string(fixture) {
			t.Fatalf("bad import scope/data: %v %v %s", app, err, data)
		}
		if app.GetString("slug") == "invalid" {
			return rejected
		}
		return nil
	})
	var output bytes.Buffer
	if slug, err := s.exportApp(a.ID, &output); err != nil || slug != "site" {
		t.Fatalf("export: %s %v", slug, err)
	}
	reader := bytes.NewReader(output.Bytes())
	if _, err := s.importApp(reader, reader.Size(), "invalid"); !errors.Is(err, rejected) {
		t.Fatalf("failed data import returned %v", err)
	}
	if _, err := s.Lookup("invalid"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("failed imported app visible: %v", err)
	}
	imported, err := s.importApp(reader, reader.Size(), "imported")
	if err != nil {
		t.Fatal(err)
	}
	if imported.ID == a.ID || imported.ActiveVersion == a.ActiveVersion {
		t.Fatal("import reused platform IDs")
	}
	asset(t, s, "imported", "/", 200, "original")
	if script, err := s.WorkerScript(imported.ID, "check"); err != nil || string(script) != "portable worker" {
		t.Fatalf("portable worker %q %v", script, err)
	}
}

func TestPocketBaseBackupIncludesBuilds(t *testing.T) {
	s := testHosting(t)
	a, err := stageArchive(t, s, App{Name: "Site", Slug: "site", Enabled: true}, map[string]string{"index.html": "original", "workers/task.js": "worker"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.stage, "upload-pending"), []byte("staging"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.app.CreateBackup("test.zip"); err != nil {
		t.Fatal(err)
	}
	r, err := zip.OpenReader(filepath.Join(s.app.DataDir(), core.LocalBackupsDirName, "test.zip"))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	want := map[string]bool{
		"data.db": false,
		"applications/" + a.ID + "/" + a.ActiveVersion + "/build/index.html": false,
		"applications/" + a.ID + "/" + a.ActiveVersion + "/workers/task.js":  false,
	}
	for _, part := range r.File {
		if strings.Contains(part.Name, "upload-pending") {
			t.Fatal("backup included staging")
		}
		if _, ok := want[part.Name]; ok {
			want[part.Name] = true
		}
	}
	for name, found := range want {
		if !found {
			t.Fatalf("backup missing %s", name)
		}
	}
}
