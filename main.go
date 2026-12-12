package main

import (
	"bytes"
	"embed"
	"html/template"
	"io/fs"
	"log"
	"net/http"

	"ganigeorgiev.com/pocketbase/pocketbase"
	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

//go:embed web/templates/dashboard.html web/static
var webFiles embed.FS

func main() {
	dashboard, err := template.ParseFS(webFiles, "web/templates/dashboard.html")
	if err != nil {
		log.Fatal(err)
	}

	staticFiles, err := fs.Sub(webFiles, "web/static")
	if err != nil {
		log.Fatal(err)
	}

	app := pocketbase.NewWithConfig(pocketbase.Config{DefaultDataDir: "pb_data"})
	app.OnServe().BindFunc(func(event *core.ServeEvent) error {
		event.Router.GET("/{$}", func(request *core.RequestEvent) error {
			var page bytes.Buffer
			if err := dashboard.Execute(&page, nil); err != nil {
				return err
			}
			return request.HTML(http.StatusOK, page.String())
		})
		event.Router.GET("/healthz", func(request *core.RequestEvent) error {
			return request.JSON(http.StatusOK, map[string]string{"status": "ok"})
		}).Bind(apis.SkipSuccessActivityLog())
		event.Router.GET("/static/{path...}", apis.Static(staticFiles, false))
		event.Router.GET("/_platform/ui/v1/yard.css", func(request *core.RequestEvent) error {
			return request.FileFS(staticFiles, "css/yard.css")
		})
		return event.Next()
	})
	if err := app.Start(); err != nil {
		log.Fatal(err)
	}
}
