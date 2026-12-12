package access

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

const (
	usersCollection = "users"
	callbackPath    = "/_platform/session/callback"
	signInPath      = "/_platform/sign-in"
)

// HostedApp is the routing identity of an enabled deployment.
type HostedApp struct {
	ID     string
	Public bool
	Assets http.Handler
}

type Routes struct {
	Management     http.Handler
	PlatformAssets http.Handler
	Lookup         func(slug string) (HostedApp, bool)
	API            func(w http.ResponseWriter, r *http.Request, appID string)
}

type Service struct {
	app         core.App
	config      Config
	origins     origins
	page        *template.Template
	users       *core.Collection
	dummyUser   *core.Record
	routes      Routes
	workspaces  *ticketStore
	appSessions *ticketStore
	requests    *ticketStore
	handoffs    *ticketStore
	otp         *ticketStore
	rate        attempts
	setupMu     sync.Mutex
}

func New(app core.App, config Config, page *template.Template, routes Routes) (*Service, error) {
	origins, err := config.origins()
	if err != nil {
		return nil, err
	}
	users, err := app.FindCollectionByNameOrId(usersCollection)
	if err != nil {
		return nil, err
	}
	if config.MFA && !app.Settings().SMTP.Enabled {
		return nil, fmt.Errorf("email MFA requires SMTP")
	}
	users.ResetPasswordTemplate = core.EmailTemplate{
		Subject: "Reset your TinyAppYard password",
		Body:    "<p>Use this link to reset your TinyAppYard password.</p><p><a href=\"{APP_URL}/reset-password?token={TOKEN}\">Reset password</a></p>",
	}
	dummyUser := core.NewRecord(users)
	dummyUser.SetRandomPassword()
	return &Service{
		app: app, config: config, origins: origins, page: page, users: users, dummyUser: dummyUser, routes: routes,
		workspaces: newStore(10000), appSessions: newStore(20000), requests: newStore(5000),
		handoffs: newStore(5000), otp: newStore(2000),
	}, nil
}

func (s *Service) AppURL(slug string) string {
	if !label.MatchString(slug) {
		return ""
	}
	return s.origins.appOrigin(slug)
}

type requestContext struct {
	record       *core.Record
	session      ticket
	origin       string
	workspaceKey string
}

type contextKey struct{}

func authContext(r *http.Request) requestContext {
	value, _ := r.Context().Value(contextKey{}).(requestContext)
	return value
}

func withAuth(r *http.Request, value requestContext) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), contextKey{}, value))
}

func User(r *http.Request) *core.Record { return authContext(r).record }
func CSRF(r *http.Request) string       { return authContext(r).session.csrf }

// ValidMutation validates the workspace origin and the session's form or header token.
func ValidMutation(r *http.Request) bool {
	auth := authContext(r)
	if auth.record == nil || !sameOrigin(r, auth.origin) {
		return false
	}
	token := r.Header.Get("X-CSRF-Token")
	if token == "" {
		token = r.PostFormValue("csrf")
	}
	return matches(token, auth.session.csrf)
}

func sameOrigin(r *http.Request, origin string) bool {
	values := r.Header.Values("Origin")
	return origin != "" && len(values) == 1 && values[0] == origin
}

func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host := strings.ToLower(r.Host)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if s.origins.secure {
		w.Header().Set("Strict-Transport-Security", "max-age=31536000")
	}
	if host == s.origins.manage.Host {
		s.serveManagement(w, r)
		return
	}
	if slug := s.origins.appSlug(host); slug != "" && s.routes.Lookup != nil {
		if app, ok := s.routes.Lookup(slug); ok && app.ID != "" {
			s.serveApp(w, r, slug, app)
			return
		}
	}
	http.NotFound(w, r)
}

func (s *Service) workspace(r *http.Request) requestContext {
	result := requestContext{origin: s.config.Origin, workspaceKey: s.cookie(r, "workspace")}
	result.record, result.session = s.workspaceUser(result.workspaceKey)
	return result
}

func (s *Service) workspaceUser(key string) (*core.Record, ticket) {
	entry, found := s.workspaces.get(key)
	if !found {
		return nil, ticket{}
	}
	user, err := s.app.FindAuthRecordByToken(entry.userToken, core.TokenTypeAuth)
	if err != nil || user.Collection().Id != s.users.Id {
		s.workspaces.remove(key)
		return nil, ticket{}
	}
	return user, entry
}

func (s *Service) serveManagement(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Referrer-Policy", "strict-origin")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'; object-src 'none'")
	path := r.URL.Path
	if path == "/health" || path == "/healthz" {
		if requireRead(w, r) {
			jsonResponse(w, http.StatusOK, map[string]string{"status": "ok"})
		}
		return
	}
	if nativePath(path) {
		http.NotFound(w, r)
		return
	}
	if strings.HasPrefix(path, "/static/") || isPlatformAsset(path) {
		s.servePlatformAsset(w, r)
		return
	}

	w.Header().Set("Cache-Control", "no-store")
	auth := s.workspace(r)
	r = withAuth(r, auth)
	switch path {
	case "/setup":
		s.setup(w, r)
	case "/login":
		s.login(w, r)
	case "/mfa":
		s.verifyMFA(w, r)
	case "/continue":
		s.continueSignIn(w, r)
	case "/authorize":
		if requireRead(w, r) {
			s.finishSignIn(w, r, r.URL.Query().Get("request"))
		}
	case "/recover":
		s.recover(w, r)
	case "/reset-password":
		s.resetPassword(w, r)
	default:
		if auth.record == nil {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		switch path {
		case "/logout":
			s.logout(w, r)
		case "/users/new":
			s.addUser(w, r)
		default:
			if s.routes.Management == nil {
				http.NotFound(w, r)
				return
			}
			s.routes.Management.ServeHTTP(w, r)
		}
	}
}

func (s *Service) serveApp(w http.ResponseWriter, r *http.Request, slug string, app HostedApp) {
	path := r.URL.Path
	if nativePath(path) {
		http.NotFound(w, r)
		return
	}
	if isPlatformAsset(path) {
		s.servePlatformAsset(w, r)
		return
	}
	if path == callbackPath {
		s.completeHandoff(w, r, app.ID)
		return
	}
	if path == signInPath {
		if requireRead(w, r) {
			returnTo, ok := localDestination(r.URL.Query().Get("return"))
			if !ok {
				http.Error(w, "Invalid return path", http.StatusBadRequest)
				return
			}
			s.beginHandoff(w, r, app.ID, returnTo)
		}
		return
	}
	if path == "/_platform" || strings.HasPrefix(path, "/_platform/") {
		if strings.HasPrefix(path, "/_platform/v1/") {
			s.serveAPI(w, r, slug, app.ID)
			return
		}
		http.NotFound(w, r)
		return
	}
	if !app.Public {
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
		if _, session := s.appUser(r, app.ID); session.parent == "" {
			if !requireRead(w, r) {
				return
			}
			if destination := r.Header.Get("Sec-Fetch-Dest"); destination != "" && destination != "document" && destination != "iframe" {
				http.Error(w, "Sign in required", http.StatusUnauthorized)
				return
			}
			returnTo, ok := localDestination(r.URL.RequestURI())
			if !ok {
				http.Error(w, "Invalid return path", http.StatusBadRequest)
				return
			}
			s.beginHandoff(w, r, app.ID, returnTo)
			return
		}
	}
	if app.Assets == nil {
		http.NotFound(w, r)
		return
	}
	app.Assets.ServeHTTP(w, r)
}

func nativePath(path string) bool {
	return path == "/_" || strings.HasPrefix(path, "/_/") || path == "/api" || strings.HasPrefix(path, "/api/")
}

func isPlatformAsset(path string) bool {
	switch path {
	case "/_platform/sdk.js", "/_platform/sdk.d.ts", "/_platform/ui/v1/yard.css",
		"/_platform/ui/v1/fonts/inter-latin.woff2", "/_platform/ui/v1/fonts/jetbrains-mono-latin.woff2":
		return true
	}
	return false
}

func (s *Service) servePlatformAsset(w http.ResponseWriter, r *http.Request) {
	if s.routes.PlatformAssets == nil {
		http.NotFound(w, r)
		return
	}
	if requireRead(w, r) {
		s.routes.PlatformAssets.ServeHTTP(w, r)
	}
}

func requireRead(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return true
	}
	w.Header().Set("Allow", "GET, HEAD")
	http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	return false
}

func jsonResponse(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func jsonError(w http.ResponseWriter, status int, code, message string) {
	jsonResponse(w, status, map[string]any{"error": map[string]string{"code": code, "message": message}})
}

func (s *Service) cookieName(name string) string {
	if s.origins.secure {
		return "__Host-yard-" + name
	}
	return "yard-" + name
}

func (s *Service) setCookie(w http.ResponseWriter, name, value string, duration time.Duration) {
	maxAge := int(duration / time.Second)
	if duration < 0 {
		maxAge = -1
	}
	http.SetCookie(w, &http.Cookie{
		Name: s.cookieName(name), Value: value, Path: "/", HttpOnly: true, Secure: s.origins.secure,
		SameSite: http.SameSiteLaxMode, MaxAge: maxAge,
	})
}

func (s *Service) cookie(r *http.Request, name string) string {
	cookies := r.CookiesNamed(s.cookieName(name))
	if len(cookies) != 1 {
		return ""
	}
	return cookies[0].Value
}

func (s *Service) newWorkspace(w http.ResponseWriter, r *http.Request, user *core.Record) bool {
	token, err := user.NewAuthToken()
	if err != nil {
		return false
	}
	key := s.workspaces.put(ticket{userToken: token, csrf: rand.Text(), expires: time.Now().Add(workspaceTTL)})
	if key == "" {
		return false
	}
	s.workspaces.remove(s.cookie(r, "workspace"))
	s.setCookie(w, "workspace", key, workspaceTTL)
	s.setCookie(w, "form", "", -1)
	return true
}

func (s *Service) logout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !readForm(w, r) || !checkMutation(w, r) {
		return
	}
	s.workspaces.remove(authContext(r).workspaceKey)
	s.setCookie(w, "workspace", "", -1)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (s *Service) appUser(r *http.Request, appID string) (*core.Record, ticket) {
	key := s.cookie(r, "app")
	entry, found := s.appSessions.get(key)
	if !found || entry.appID != appID {
		return nil, ticket{}
	}
	user, _ := s.workspaceUser(entry.parent)
	if user == nil {
		s.appSessions.remove(key)
		return nil, ticket{}
	}
	return user, entry
}

func (s *Service) serveAPI(w http.ResponseWriter, r *http.Request, slug, appID string) {
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	w.Header().Set("Cache-Control", "private, no-store")
	user, session := s.appUser(r, appID)
	if user == nil {
		jsonError(w, http.StatusUnauthorized, "unauthenticated", "Sign in required")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		if !sameOrigin(r, s.AppURL(slug)) || !matches(r.Header.Get("X-CSRF-Token"), session.csrf) {
			jsonError(w, http.StatusForbidden, "forbidden", "Invalid request origin or CSRF token")
			return
		}
	}
	switch r.URL.Path {
	case "/_platform/v1/session", "/_platform/v1/csrf-token":
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			jsonError(w, http.StatusMethodNotAllowed, "method_not_allowed", "Method not allowed")
		} else if r.URL.Path == "/_platform/v1/session" {
			jsonResponse(w, http.StatusOK, map[string]any{"appId": appID, "userId": user.Id, "authenticated": true})
		} else {
			jsonResponse(w, http.StatusOK, map[string]string{"csrfToken": session.csrf})
		}
	default:
		if s.routes.API == nil {
			jsonError(w, http.StatusNotFound, "not_found", "Endpoint not found")
			return
		}
		s.routes.API(w, withAuth(r, requestContext{record: user, session: session, origin: s.AppURL(slug)}), appID)
	}
}

func localDestination(path string) (string, bool) {
	if path == "" {
		return "/", true
	}
	value, err := url.ParseRequestURI(path)
	if err != nil || !strings.HasPrefix(path, "/") || !strings.HasPrefix(value.Path, "/") ||
		strings.HasPrefix(value.Path, "//") || strings.Contains(value.Path, "\\") ||
		strings.ContainsAny(value.Path, "\r\n\t") || value.Host != "" || value.Scheme != "" ||
		value.Path == "/_platform" || strings.HasPrefix(value.Path, "/_platform/") || nativePath(value.Path) {
		return "", false
	}
	return value.RequestURI(), true
}
