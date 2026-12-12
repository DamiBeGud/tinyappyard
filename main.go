package main

import (
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/DamiBeGud/tinyappyard/internal/access"
	"github.com/DamiBeGud/tinyappyard/internal/baas"
	"github.com/DamiBeGud/tinyappyard/internal/hosting"
	"github.com/DamiBeGud/tinyappyard/internal/workers"
)

//go:embed web/templates/auth.html web/static
var webFiles embed.FS

func main() {
	authPage, err := template.ParseFS(webFiles, "web/templates/auth.html")
	if err != nil {
		log.Fatal(err)
	}
	staticFiles, err := fs.Sub(webFiles, "web/static")
	if err != nil {
		log.Fatal(err)
	}
	config, err := loadConfig()
	if err != nil {
		log.Fatal(err)
	}

	app := pocketbase.NewWithConfig(pocketbase.Config{DefaultDataDir: envOr("TINYAPPYARD_DATA_DIR", "pb_data")})
	app.OnServe().BindFunc(func(event *core.ServeEvent) error {
		handler, err := buildHandler(event.App, config, authPage, staticFiles)
		if err != nil {
			return err
		}
		event.InstallerFunc = nil
		event.StartBannerFunc = nil
		if err := event.Next(); err != nil {
			return err
		}
		event.Server.Handler = handler
		event.App.Logger().Info("TinyAppYard started", "origin", config.Origin, "appDomain", config.AppDomain)
		return nil
	})
	if err := app.Start(); err != nil {
		log.Fatal(err)
	}
}

func loadConfig() (access.Config, error) {
	config := access.Config{
		Origin:     envOr("TINYAPPYARD_ORIGIN", "http://localhost:8090"),
		AppDomain:  envOr("TINYAPPYARD_APP_DOMAIN", "apps.localhost"),
		SetupToken: os.Getenv("TINYAPPYARD_SETUP_TOKEN"),
	}
	mfa, err := strconv.ParseBool(envOr("TINYAPPYARD_MFA", "false"))
	if err != nil {
		return access.Config{}, fmt.Errorf("invalid TINYAPPYARD_MFA: %w", err)
	}
	config.MFA = mfa
	return config, nil
}

func envOr(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func buildHandler(app core.App, config access.Config, authPage *template.Template, staticFiles fs.FS) (http.Handler, error) {
	if err := access.ConfigureEmail(app, config.Origin); err != nil {
		return nil, err
	}
	if err := baas.ConfigureStorage(app); err != nil {
		return nil, err
	}
	hostingService, err := hosting.New(app, app.DataDir())
	if err != nil {
		return nil, err
	}
	dataService := baas.New(app)
	hostingService.SetDataTransfer(dataService.Export, dataService.Import)
	hostingService.SetDataDelete(dataService.Delete)
	hostingService.SetDataExplorer(dataService.Explore)
	workerService, err := workers.New(app, config.Origin, config.AppDomain, func(appID, name string) ([]byte, error) {
		script, err := hostingService.WorkerScript(appID, name)
		if errors.Is(err, hosting.ErrNotFound) {
			return nil, workers.ErrNotFound
		}
		return script, err
	})
	if err != nil {
		return nil, err
	}
	var setSecret func(string, string, string) error
	if workerService.SecretWritesEnabled() {
		setSecret = workerService.SetSecret
	}
	hostingService.SetWorkerSecrets(workerService.SecretNames, setSecret, workerService.RemoveSecret)
	hostingService.SetWorkerSecretsDelete(workerService.DeleteSecrets)
	dashboard := http.NewServeMux()
	handler, err := access.New(app, config, authPage, access.Routes{
		Management:     dashboard,
		PlatformAssets: platformAssets(staticFiles),
		Lookup: func(slug string) (access.HostedApp, bool) {
			app, err := hostingService.Lookup(slug)
			if err != nil || !app.Enabled {
				return access.HostedApp{}, false
			}
			return access.HostedApp{
				ID: app.ID, Public: app.Public, Assets: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					hostingService.ServeAssets(w, r, app)
				}),
			}, true
		},
		API: func(w http.ResponseWriter, r *http.Request, appID string) {
			if strings.HasPrefix(r.URL.Path, workers.Prefix) {
				workerService.ServeApp(w, r, appID)
				return
			}
			dataService.ServeApp(w, r, appID)
		},
	})
	if err != nil {
		return nil, err
	}
	hostingService.RegisterDashboard(dashboard, handler.AppURL)
	return handler, nil
}

func platformAssets(staticFiles fs.FS) http.Handler {
	files := http.FileServerFS(staticFiles)
	mux := http.NewServeMux()
	mux.Handle("/static/", http.StripPrefix("/static", files))
	aliases := map[string]string{
		"/_platform/ui/v1/yard.css":                         "css/yard.css",
		"/_platform/ui/v1/fonts/inter-latin.woff2":          "fonts/inter-latin.woff2",
		"/_platform/ui/v1/fonts/jetbrains-mono-latin.woff2": "fonts/jetbrains-mono-latin.woff2",
		"/_platform/sdk.js":                                 "sdk/yard.js",
		"/_platform/sdk.d.ts":                               "sdk/yard.d.ts",
	}
	for route, file := range aliases {
		mux.HandleFunc(route, func(w http.ResponseWriter, r *http.Request) {
			http.ServeFileFS(w, r, staticFiles, file)
		})
	}
	return mux
}
