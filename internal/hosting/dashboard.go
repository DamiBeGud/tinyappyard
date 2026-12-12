package hosting

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"github.com/DamiBeGud/tinyappyard/internal/access"
	"github.com/DamiBeGud/tinyappyard/web"
)

//go:embed dashboard.css
var dashboardCSS []byte

var backupPattern = regexp.MustCompile(`^[a-zA-Z0-9_.-]+[.]zip$`)
var secretPattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)

type appCard struct {
	App
	URL string
}

type page struct {
	Page, Title, CSRF, Query, Theme, Error, URL, Data string
	App                                               App
	Import                                            bool
	Versions                                          []version
	Apps                                              []appCard
	Backups, Secrets                                  []string
	SecretsEnabled, SecretsWritable                   bool
}

type dashboard struct {
	service *Service
	appURL  func(string) string
}

func (s *Service) SetWorkerSecrets(list func(string) ([]string, error), set func(string, string, string) error, remove func(string, string) error) {
	s.listSecrets, s.setSecret, s.removeSecret = list, set, remove
}

func (s *Service) RegisterDashboard(mux *http.ServeMux, appURL func(string) string) {
	d := dashboard{s, appURL}
	mux.HandleFunc("GET /{$}", d.list)
	mux.HandleFunc("GET /_yard/dashboard.css", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		_, _ = w.Write(dashboardCSS)
	})
	mux.HandleFunc("GET /apps/new", d.publishPage)
	mux.HandleFunc("POST /apps/new", d.upload(false, false))
	mux.HandleFunc("GET /apps/import", d.publishPage)
	mux.HandleFunc("POST /apps/import", d.upload(true, false))
	mux.HandleFunc("GET /apps/{id}", d.manage)
	mux.HandleFunc("POST /apps/{id}", d.edit)
	mux.HandleFunc("POST /apps/{id}/delete", d.delete)
	mux.HandleFunc("POST /apps/{id}/versions", d.upload(false, true))
	mux.HandleFunc("POST /apps/{id}/versions/{version}", d.versionAction)
	mux.HandleFunc("GET /apps/{id}/data", d.data)
	mux.HandleFunc("GET /apps/{id}/export", d.export)
	mux.HandleFunc("POST /apps/{id}/secrets", d.secret(false))
	mux.HandleFunc("POST /apps/{id}/secrets/delete", d.secret(true))
	mux.HandleFunc("GET /settings", d.settings)
	mux.HandleFunc("POST /settings/theme", d.theme)
	mux.HandleFunc("POST /settings/backups", d.createBackup)
	mux.HandleFunc("GET /settings/backups/{key}", d.downloadBackup)
}

func (d dashboard) render(w http.ResponseWriter, r *http.Request, p page, status int) {
	p.CSRF = access.CSRF(r)
	p.Theme = "dark"
	if cookie, err := r.Cookie("yard_theme"); err == nil && cookie.Value == "light" {
		p.Theme = "light"
	}
	var out bytes.Buffer
	if err := web.Dashboard.ExecuteTemplate(&out, "dashboard.html", p); err != nil {
		d.service.app.Logger().Error("render dashboard", "error", err)
		http.Error(w, "Could not render the dashboard", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = out.WriteTo(w)
}

func (d dashboard) failure(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	d.service.app.Logger().Error("manage app", "error", err)
	http.Error(w, "The workspace operation could not be completed.", http.StatusInternalServerError)
}

func (d dashboard) list(w http.ResponseWriter, r *http.Request) {
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	records, err := d.service.app.FindRecordsByFilter(apps, "deleted = false && (name ~ {:q} || slug ~ {:q} || description ~ {:q})", "name", 0, 0, dbx.Params{"q": query})
	if err != nil {
		d.failure(w, r, err)
		return
	}
	p := page{Page: "list", Title: "Your yard", Query: query}
	for _, record := range records {
		a := fromRecord(record)
		p.Apps = append(p.Apps, appCard{a, d.appURL(a.Slug)})
	}
	d.render(w, r, p, http.StatusOK)
}

func (d dashboard) publishPage(w http.ResponseWriter, r *http.Request) {
	importing := r.URL.Path == "/apps/import"
	title := "Publish app"
	if importing {
		title = "Import app"
	}
	d.render(w, r, page{Page: "publish", Title: title, Import: importing}, http.StatusOK)
}

func formApp(r *http.Request) App {
	return App{
		Name: r.FormValue("name"), Slug: r.FormValue("slug"), Description: r.FormValue("description"), Icon: r.FormValue("icon"),
		Public: r.FormValue("public") == "on", Enabled: r.FormValue("enabled") == "on", SPA: r.FormValue("spa") == "on",
	}
}

func mutation(w http.ResponseWriter, r *http.Request) bool {
	if !access.ValidMutation(r) {
		http.Error(w, "The form expired or the request origin was rejected.", http.StatusForbidden)
		return false
	}
	return true
}

func (d dashboard) upload(importing, update bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		limit := int64(maxUpload)
		if importing {
			limit = maxPortable
		}
		r.Body = http.MaxBytesReader(w, r.Body, limit)
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			var limitError *http.MaxBytesError
			if errors.As(err, &limitError) {
				http.Error(w, "Upload exceeds its size limit.", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "Could not read the upload.", http.StatusBadRequest)
			return
		}
		defer r.MultipartForm.RemoveAll()
		if !mutation(w, r) {
			return
		}
		form := formApp(r)
		files := r.MultipartForm.File["build"]
		title := "Publish app"
		var a App
		var err error
		switch {
		case importing:
			title = "Import app"
			if len(files) != 1 {
				err = errors.New("Choose one portable ZIP file.")
				break
			}
			upload, openErr := files[0].Open()
			if openErr != nil {
				err = openErr
				break
			}
			defer upload.Close()
			a, err = d.service.importApp(upload, files[0].Size, form.Slug)
		case update:
			a, err = d.service.deploy(App{ID: r.PathValue("id")}, files)
		default:
			form.Enabled = true
			if err = validateMetadata(form); err == nil {
				a, err = d.service.deploy(form, files)
			}
		}
		if err != nil {
			if update {
				d.showManage(w, r, err.Error(), http.StatusBadRequest)
				return
			}
			d.render(w, r, page{Page: "publish", Title: title, Import: importing, App: form, Error: err.Error()}, http.StatusBadRequest)
			return
		}
		http.Redirect(w, r, "/apps/"+a.ID, http.StatusSeeOther)
	}
}

func (d dashboard) manage(w http.ResponseWriter, r *http.Request) {
	d.showManage(w, r, "", http.StatusOK)
}

func (d dashboard) showManage(w http.ResponseWriter, r *http.Request, message string, status int) {
	id := r.PathValue("id")
	record, err := appRecord(d.service.app, id)
	if err != nil {
		d.failure(w, r, err)
		return
	}
	a := fromRecord(record)
	records, err := listVersions(d.service.app, id)
	if err != nil {
		d.failure(w, r, err)
		return
	}
	p := page{Page: "manage", Title: a.Name, App: a, URL: d.appURL(a.Slug), Error: message, SecretsEnabled: d.service.listSecrets != nil, SecretsWritable: d.service.setSecret != nil}
	for _, record := range records {
		p.Versions = append(p.Versions, version{ID: record.Id, Created: record.GetDateTime("created").Time().In(time.UTC).Format("2006-01-02 15:04 UTC"), Size: record.GetInt64("size"), Checksum: record.GetString("checksum")})
	}
	if p.SecretsEnabled {
		p.Secrets, err = d.service.listSecrets(id)
		if err != nil {
			d.failure(w, r, err)
			return
		}
	}
	d.render(w, r, p, status)
}

func (d dashboard) edit(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if !mutation(w, r) {
		return
	}
	if err := d.saveMetadata(r.PathValue("id"), formApp(r)); err != nil {
		d.showManage(w, r, err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, r.URL.Path, http.StatusSeeOther)
}

func (d dashboard) saveMetadata(id string, a App) error {
	s := d.service
	s.mu.Lock()
	defer s.mu.Unlock()
	record, err := appRecord(s.app, id)
	if err != nil {
		return err
	}
	a.Slug = record.GetString("slug")
	if err := validateMetadata(a); err != nil {
		return err
	}
	setMetadata(record, a)
	return s.app.Save(record)
}

func (d dashboard) versionAction(w http.ResponseWriter, r *http.Request) {
	if !mutation(w, r) {
		return
	}
	action := r.FormValue("action")
	if action != "activate" && action != "delete" {
		http.Error(w, "Unknown version action.", http.StatusBadRequest)
		return
	}
	id := r.PathValue("id")
	if err := d.service.changeVersion(id, r.PathValue("version"), action == "delete"); err != nil {
		d.showManage(w, r, err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, "/apps/"+id, http.StatusSeeOther)
}

func (d dashboard) delete(w http.ResponseWriter, r *http.Request) {
	if !mutation(w, r) {
		return
	}
	id := r.PathValue("id")
	record, err := appRecord(d.service.app, id)
	if err != nil {
		d.failure(w, r, err)
		return
	}
	if r.FormValue("confirm") != record.GetString("slug") {
		d.showManage(w, r, "Type the app slug to confirm deletion.", http.StatusBadRequest)
		return
	}
	if err := d.service.deleteApp(id); err != nil {
		d.failure(w, r, err)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (d dashboard) data(w http.ResponseWriter, r *http.Request) {
	s := d.service
	record, err := appRecord(s.app, r.PathValue("id"))
	if err != nil {
		d.failure(w, r, err)
		return
	}
	p := page{Page: "data", Title: "Data explorer", App: fromRecord(record)}
	if s.exploreData != nil {
		data, err := s.exploreData(record.Id)
		if err != nil {
			d.failure(w, r, err)
			return
		}
		var out bytes.Buffer
		if err := json.Indent(&out, data, "", "  "); err != nil {
			d.failure(w, r, err)
			return
		}
		p.Data = out.String()
	}
	d.render(w, r, p, http.StatusOK)
}

func (d dashboard) export(w http.ResponseWriter, r *http.Request) {
	file, err := os.CreateTemp(d.service.stage, "export-")
	if err != nil {
		d.failure(w, r, err)
		return
	}
	defer os.Remove(file.Name())
	defer file.Close()
	slug, err := d.service.exportApp(r.PathValue("id"), file)
	if err != nil {
		d.failure(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", slug+".zip"))
	http.ServeContent(w, r, slug+".zip", time.Time{}, file)
}

func (d dashboard) settings(w http.ResponseWriter, r *http.Request) {
	p := page{Page: "settings", Title: "Settings"}
	fsys, err := d.service.app.NewBackupsFilesystem()
	if err != nil {
		d.failure(w, r, err)
		return
	}
	defer fsys.Close()
	fsys.SetContext(r.Context())
	backups, err := fsys.List("")
	if err != nil {
		d.failure(w, r, err)
		return
	}
	for _, backup := range backups {
		if backupPattern.MatchString(backup.Key) {
			p.Backups = append(p.Backups, backup.Key)
		}
	}
	d.render(w, r, p, http.StatusOK)
}

func (d dashboard) theme(w http.ResponseWriter, r *http.Request) {
	if !mutation(w, r) {
		return
	}
	theme := r.FormValue("theme")
	if theme != "light" && theme != "dark" {
		http.Error(w, "Unknown theme.", http.StatusBadRequest)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: "yard_theme", Value: theme, Path: "/", MaxAge: 365 * 24 * 60 * 60, Secure: r.URL.Scheme == "https" || r.TLS != nil, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, "/settings", http.StatusSeeOther)
}

func (d dashboard) createBackup(w http.ResponseWriter, r *http.Request) {
	if !mutation(w, r) {
		return
	}
	s := d.service
	s.mu.Lock()
	err := s.app.CreateBackup("")
	s.mu.Unlock()
	if err != nil {
		d.failure(w, r, err)
		return
	}
	http.Redirect(w, r, "/settings", http.StatusSeeOther)
}

func (d dashboard) downloadBackup(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !backupPattern.MatchString(key) || filepath.Base(key) != key {
		http.NotFound(w, r)
		return
	}
	fsys, err := d.service.app.NewBackupsFilesystem()
	if err != nil {
		d.failure(w, r, err)
		return
	}
	defer fsys.Close()
	fsys.SetContext(r.Context())
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", key))
	if err := fsys.Serve(w, r, key, key); err != nil {
		d.failure(w, r, err)
	}
}

func (d dashboard) secret(remove bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s := d.service
		if s.listSecrets == nil || remove && s.removeSecret == nil {
			http.NotFound(w, r)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 40<<10)
		if !mutation(w, r) {
			return
		}
		if !remove && s.setSecret == nil {
			d.showManage(w, r, "Set TINYAPPYARD_WORKER_KEY on the server to save worker secrets.", http.StatusServiceUnavailable)
			return
		}
		id := r.PathValue("id")
		name := r.FormValue("name")
		value := r.FormValue("value")
		if !secretPattern.MatchString(name) || (!remove && (len(value) == 0 || len(value) > 4096)) {
			d.showManage(w, r, "Enter a valid secret name and a value up to 4096 bytes.", http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		_, err := appRecord(s.app, id)
		if err == nil {
			if remove {
				err = s.removeSecret(id, name)
			} else {
				err = s.setSecret(id, name, value)
			}
		}
		s.mu.Unlock()
		if err != nil {
			d.failure(w, r, err)
			return
		}
		http.Redirect(w, r, "/apps/"+id, http.StatusSeeOther)
	}
}
