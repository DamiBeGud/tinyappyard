package web

import (
	"embed"
	"html/template"
)

//go:embed templates/dashboard*.html
var dashboardFS embed.FS

var Dashboard = template.Must(template.ParseFS(dashboardFS, "templates/dashboard*.html"))
