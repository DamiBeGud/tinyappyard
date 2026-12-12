package hosting

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

const apps = "yard_apps"
const versions = "yard_versions"
const maxVersions = 10

var (
	ErrNotFound = errors.New("app or version not found")
	errSlug     = errors.New("Use a unique slug with up to 63 lowercase letters, digits and interior hyphens.")
	slugPattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
)

type App struct {
	ID            string `json:"-"`
	Name          string `json:"name"`
	Slug          string `json:"slug"`
	Description   string `json:"description"`
	Icon          string `json:"icon,omitempty"`
	ActiveVersion string `json:"-"`
	Public        bool   `json:"public"`
	Enabled       bool   `json:"enabled"`
	SPA           bool   `json:"spa"`
}

type Service struct {
	app           core.App
	builds        string
	stage         string
	mu            sync.RWMutex
	exportData    func(string) (json.RawMessage, error)
	importData    func(core.App, string, json.RawMessage) error
	deleteData    func(core.App, string) error
	exploreData   func(string) (json.RawMessage, error)
	listSecrets   func(string) ([]string, error)
	setSecret     func(string, string, string) error
	removeSecret  func(string, string) error
	deleteSecrets func(core.App, string) error
}

func New(app core.App, root string) (*Service, error) {
	s := &Service{app: app, builds: filepath.Join(root, "applications"), stage: filepath.Join(root, core.LocalTempDirName, "yard-staging")}
	for _, dir := range []string{s.builds, s.stage} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return nil, err
		}
	}
	if err := initSchema(app); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Service) SetDataTransfer(export func(string) (json.RawMessage, error), imp func(core.App, string, json.RawMessage) error) {
	s.exportData, s.importData = export, imp
}

func (s *Service) SetWorkerSecretsDelete(fn func(core.App, string) error) { s.deleteSecrets = fn }

func (s *Service) SetDataDelete(fn func(core.App, string) error)            { s.deleteData = fn }
func (s *Service) SetDataExplorer(fn func(string) (json.RawMessage, error)) { s.exploreData = fn }

func initSchema(app core.App) error {
	return app.RunInTransaction(func(tx core.App) error {
		for _, name := range []string{apps, versions} {
			if _, err := tx.FindCollectionByNameOrId(name); err == nil {
				continue
			} else if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			collection := core.NewBaseCollection(name)
			switch name {
			case apps:
				collection.Fields.Add(
					&core.TextField{Name: "name", Required: true, Max: 100},
					&core.TextField{Name: "slug", Required: true, Max: 63, Pattern: slugPattern.String()},
					&core.TextField{Name: "description", Max: 1000},
					&core.TextField{Name: "icon", Max: 16},
					&core.TextField{Name: "active_version", Max: 15},
					&core.BoolField{Name: "public"},
					&core.BoolField{Name: "enabled"},
					&core.BoolField{Name: "spa"},
					&core.BoolField{Name: "deleted"},
					&core.AutodateField{Name: "updated", OnCreate: true, OnUpdate: true},
				)
				collection.AddIndex("idx_yard_apps_slug", true, "slug", "")
			case versions:
				collection.Fields.Add(
					&core.TextField{Name: "app_id", Required: true, Max: 15},
					&core.TextField{Name: "checksum", Required: true, Max: 64},
					&core.NumberField{Name: "size", OnlyInt: true},
					&core.AutodateField{Name: "created", OnCreate: true},
				)
				collection.AddIndex("idx_yard_versions_app", false, "app_id", "")
			}
			if err := tx.Save(collection); err != nil {
				return err
			}
		}
		return nil
	})
}

func fromRecord(r *core.Record) App {
	return App{ID: r.Id, Name: r.GetString("name"), Slug: r.GetString("slug"), Description: r.GetString("description"), Icon: r.GetString("icon"), ActiveVersion: r.GetString("active_version"), Public: r.GetBool("public"), Enabled: r.GetBool("enabled"), SPA: r.GetBool("spa")}
}

func (s *Service) Lookup(slug string) (App, error) {
	r, err := s.app.FindFirstRecordByData(apps, "slug", slug)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return App{}, ErrNotFound
		}
		return App{}, err
	}
	if r.GetBool("deleted") {
		return App{}, ErrNotFound
	}
	return fromRecord(r), nil
}

func appRecord(db core.App, id string) (*core.Record, error) {
	r, err := db.FindRecordById(apps, id)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && r.GetBool("deleted")) {
		return nil, ErrNotFound
	}
	return r, err
}

func validateMetadata(a App) error {
	if !slugPattern.MatchString(a.Slug) {
		return errSlug
	}
	if strings.TrimSpace(a.Name) == "" {
		return errors.New("Enter an app name.")
	}
	if len([]rune(a.Name)) > 100 || len([]rune(a.Description)) > 1000 || len([]rune(a.Icon)) > 16 {
		return errors.New("App name, description or icon exceeds its length limit.")
	}
	return nil
}

func setMetadata(r *core.Record, a App) {
	r.Set("name", strings.TrimSpace(a.Name))
	r.Set("description", strings.TrimSpace(a.Description))
	r.Set("icon", strings.TrimSpace(a.Icon))
	r.Set("public", a.Public)
	r.Set("enabled", a.Enabled)
	r.Set("spa", a.SPA)
}

func (s *Service) versionPath(appID, versionID string) string {
	return filepath.Join(s.builds, appID, versionID)
}

type version struct {
	ID       string
	Created  string
	Size     int64
	Checksum string
}

func listVersions(db core.App, appID string) ([]*core.Record, error) {
	return db.FindRecordsByFilter(versions, "app_id = {:id}", "-created", 0, 0, dbx.Params{"id": appID})
}

func (s *Service) saveBuild(a App, staged string, size int64, checksum string, data json.RawMessage) (App, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var deployed string
	err := s.app.RunInTransaction(func(tx core.App) error {
		var r *core.Record
		if a.ID == "" {
			if err := validateMetadata(a); err != nil {
				return err
			}
			if _, err := tx.FindFirstRecordByData(apps, "slug", a.Slug); !errors.Is(err, sql.ErrNoRows) {
				if err != nil {
					return err
				}
				return errSlug
			}
			c, err := tx.FindCollectionByNameOrId(apps)
			if err != nil {
				return err
			}
			r = core.NewRecord(c)
			r.Set("slug", a.Slug)
			setMetadata(r, a)
			if err := tx.Save(r); err != nil {
				return err
			}
		} else {
			var err error
			r, err = appRecord(tx, a.ID)
			if err != nil {
				return err
			}
			existing, err := listVersions(tx, a.ID)
			if err != nil {
				return err
			}
			if len(existing) >= maxVersions {
				return fmt.Errorf("Delete an inactive version before adding another. Each app supports %d versions.", maxVersions)
			}
		}
		c, err := tx.FindCollectionByNameOrId(versions)
		if err != nil {
			return err
		}
		v := core.NewRecord(c)
		v.Set("app_id", r.Id)
		v.Set("size", size)
		v.Set("checksum", checksum)
		if err := tx.Save(v); err != nil {
			return err
		}
		target := s.versionPath(r.Id, v.Id)
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			return err
		}
		if err := os.Rename(staged, target); err != nil {
			return err
		}
		deployed = target
		if len(data) > 0 {
			if s.importData == nil {
				return errors.New("This instance cannot import app data.")
			}
			if err := s.importData(tx, r.Id, data); err != nil {
				return err
			}
		}
		r.Set("active_version", v.Id)
		if err := tx.Save(r); err != nil {
			return err
		}
		a = fromRecord(r)
		return nil
	})
	if err != nil && deployed != "" {
		_ = os.RemoveAll(deployed)
	}
	return a, err
}

func (s *Service) changeVersion(appID, versionID string, remove bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := appRecord(s.app, appID)
	if err != nil {
		return err
	}
	v, err := s.app.FindRecordById(versions, versionID)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && v.GetString("app_id") != appID) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if remove {
		if r.GetString("active_version") == versionID {
			return errors.New("Activate another version before deleting this one.")
		}
		if err := s.app.Delete(v); err != nil {
			return err
		}
		return os.RemoveAll(s.versionPath(appID, versionID))
	}
	if _, err := os.Stat(filepath.Join(s.versionPath(appID, versionID), "build", "index.html")); err != nil {
		return err
	}
	r.Set("active_version", versionID)
	return s.app.Save(r)
}

func (s *Service) deleteApp(appID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.app.RunInTransaction(func(tx core.App) error {
		r, err := appRecord(tx, appID)
		if err != nil {
			return err
		}
		if s.deleteData != nil {
			if err := s.deleteData(tx, appID); err != nil {
				return err
			}
		}
		if s.deleteSecrets != nil {
			if err := s.deleteSecrets(tx, appID); err != nil {
				return err
			}
		}
		vs, err := listVersions(tx, appID)
		if err != nil {
			return err
		}
		for _, v := range vs {
			if err := tx.Delete(v); err != nil {
				return err
			}
		}
		// Keep the hostname reserved so browser storage and service workers cannot cross app identities.
		r.Set("deleted", true)
		r.Set("enabled", false)
		r.Set("active_version", "")
		r.Set("name", "Deleted app")
		r.Set("description", "")
		r.Set("icon", "")
		return tx.Save(r)
	})
	if err != nil {
		return err
	}
	return os.RemoveAll(filepath.Join(s.builds, appID))
}
