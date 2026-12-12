package access

import (
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

const workspace = "https://yard.example.test"
const privateApp = "https://private.apps.example.test"
const otherApp = "https://other.apps.example.test"
const publicApp = "https://public.apps.example.test"

type browser struct {
	t       *testing.T
	handler http.Handler
	cookies http.CookieJar
}

func newBrowser(t *testing.T, handler http.Handler) *browser {
	t.Helper()
	cookies, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &browser{t: t, handler: handler, cookies: cookies}
}

func (b *browser) visit(method, target, origin string, form url.Values, headers map[string]string, status int) *httptest.ResponseRecorder {
	b.t.Helper()
	request := httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if origin != "" {
		request.Header.Set("Origin", origin)
	}
	for key, value := range headers {
		request.Header.Set(key, value)
	}
	for _, cookie := range b.cookies.Cookies(request.URL) {
		request.AddCookie(cookie)
	}
	result := httptest.NewRecorder()
	b.handler.ServeHTTP(result, request)
	b.cookies.SetCookies(request.URL, result.Result().Cookies())
	if result.Code != status {
		b.t.Fatalf("%s %s returned %d, want %d\n%s", method, target, result.Code, status, result.Body)
	}
	return result
}

func (b *browser) get(target string, status int) *httptest.ResponseRecorder {
	b.t.Helper()
	return b.visit(http.MethodGet, target, "", nil, nil, status)
}

func (b *browser) post(target, origin string, form url.Values, status int) *httptest.ResponseRecorder {
	b.t.Helper()
	return b.visit(http.MethodPost, target, origin, form, nil, status)
}

func fixture(t *testing.T, mfa bool) (*Service, core.App) {
	t.Helper()
	app := pocketbase.NewWithConfig(pocketbase.Config{DefaultDataDir: t.TempDir()})
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := app.ResetBootstrapState(); err != nil {
			t.Error(err)
		}
	})
	app.Settings().SMTP.Enabled = mfa
	tpl := template.Must(template.New("test").Parse(`{{.Mode}}|{{.CSRF}}|{{.Request}}|{{.ContinueURL}}`))
	service, err := New(app, Config{Origin: workspace, AppDomain: "apps.example.test", SetupToken: "instance-secret", MFA: mfa}, tpl, Routes{
		Management: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, User(r).Email()+"|"+CSRF(r))
		}),
		Lookup: func(slug string) (HostedApp, bool) {
			if slug != "private" && slug != "other" && slug != "public" {
				return HostedApp{}, false
			}
			return HostedApp{ID: slug + "-immutable", Public: slug == "public", Assets: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, slug+" "+r.URL.RequestURI())
			})}, true
		},
		API: func(w http.ResponseWriter, r *http.Request, appID string) { fmt.Fprint(w, appID) },
	})
	if err != nil {
		t.Fatal(err)
	}
	return service, app
}

func splitPage(t *testing.T, result *httptest.ResponseRecorder, mode string) []string {
	t.Helper()
	fields := strings.Split(result.Body.String(), "|")
	if len(fields) < 2 || fields[0] != mode || fields[1] == "" {
		t.Fatalf("unexpected page: %q, want %s and a CSRF token", result.Body, mode)
	}
	return fields
}

func TestHostedAppHandoff(t *testing.T) {
	service, _ := fixture(t, false)
	b := newBrowser(t, service)

	b.get("https://yard.example.test.evil.test/", http.StatusNotFound)
	b.get(workspace+"/_/", http.StatusNotFound) // PocketBase's admin UI stays private.
	b.get(privateApp+"/api/collections/users", http.StatusNotFound)
	b.get(publicApp+"/portfolio", http.StatusOK)
	b.get(publicApp+"/_platform/v1/session", http.StatusUnauthorized)
	b.visit(http.MethodGet, privateApp+"/private.js", "", nil, map[string]string{"Sec-Fetch-Dest": "script"}, http.StatusUnauthorized)
	b.get(privateApp+signInPath+"?return="+url.QueryEscape("//evil.test/"), http.StatusBadRequest)

	setup := splitPage(t, b.get(workspace+"/setup", http.StatusOK), "setup")
	credentials := url.Values{"csrf": {setup[1]}, "email": {"owner@example.test"}, "password": {"a-long-test-password"}}
	b.post(workspace+"/setup", workspace, credentials, http.StatusForbidden)
	credentials.Set("setupToken", "instance-secret")
	b.post(workspace+"/setup", privateApp, credentials, http.StatusForbidden)
	b.post(workspace+"/setup", workspace, credentials, http.StatusSeeOther)
	b.get(workspace+"/setup", http.StatusNotFound)

	path := "/notes/today?filter=archived%20notes"
	authorize := b.get(privateApp+path, http.StatusSeeOther).Header().Get("Location")
	login := b.get(authorize, http.StatusSeeOther).Header().Get("Location")
	fields := splitPage(t, b.get(workspace+login, http.StatusOK), "login")
	credentials.Set("csrf", fields[1])
	credentials.Set("request", fields[2])
	workspaceResult := b.post(workspace+"/login", workspace, credentials, http.StatusSeeOther)
	cookies := workspaceResult.Result().Cookies()
	if len(cookies) == 0 || !cookies[0].Secure || !cookies[0].HttpOnly || cookies[0].Domain != "" || !strings.HasPrefix(cookies[0].Name, "__Host-") {
		t.Fatalf("unexpected workspace cookies: %v", cookies)
	}
	continuation := splitPage(t, b.get(workspace+workspaceResult.Header().Get("Location"), http.StatusOK), "continue")
	callback := b.get(workspace+continuation[3], http.StatusSeeOther).Header().Get("Location")
	newBrowser(t, service).get(callback, http.StatusBadRequest)
	b.get(strings.Replace(callback, privateApp, otherApp, 1), http.StatusBadRequest)
	if actual := b.get(callback, http.StatusSeeOther).Header().Get("Location"); actual != path {
		t.Fatalf("handoff returned %q, want %q", actual, path)
	}
	b.get(callback, http.StatusBadRequest)
	b.get(privateApp+path, http.StatusOK)

	session := b.get(privateApp+"/_platform/v1/session", http.StatusOK)
	if !strings.Contains(session.Body.String(), "private-immutable") {
		t.Fatalf("wrong app session: %s", session.Body)
	}
	// Replay the private app's session cookie on the sibling host.
	privateURL, _ := url.Parse(privateApp)
	otherURL, _ := url.Parse(otherApp)
	b.cookies.SetCookies(otherURL, b.cookies.Cookies(privateURL))
	b.get(otherApp+"/_platform/v1/session", http.StatusUnauthorized)
	csrfResult := b.get(privateApp+"/_platform/v1/csrf-token", http.StatusOK)
	var payload struct {
		CSRFToken string `json:"csrfToken"`
	}
	if err := json.Unmarshal(csrfResult.Body.Bytes(), &payload); err != nil || payload.CSRFToken == "" {
		t.Fatalf("invalid CSRF response: %s (%v)", csrfResult.Body, err)
	}
	csrf := payload.CSRFToken
	route := privateApp + "/_platform/v1/kv/my-key"
	b.visit(http.MethodPut, route, otherApp, nil, map[string]string{"X-CSRF-Token": csrf}, http.StatusForbidden)
	b.visit(http.MethodPut, route, privateApp, nil, map[string]string{"X-CSRF-Token": "wrong"}, http.StatusForbidden)
	if written := b.visit(http.MethodPut, route, privateApp, nil, map[string]string{"X-CSRF-Token": csrf}, http.StatusOK); written.Body.String() != "private-immutable" {
		t.Fatalf("write had wrong app identity: %s", written.Body)
	}

	dashboard := splitPage(t, b.get(workspace+"/", http.StatusOK), "owner@example.test")
	b.post(workspace+"/logout", privateApp, url.Values{"csrf": {dashboard[1]}}, http.StatusForbidden)
	b.post(workspace+"/logout", workspace, url.Values{"csrf": {dashboard[1]}}, http.StatusSeeOther)
	b.get(privateApp+"/_platform/v1/session", http.StatusUnauthorized)
	b.get(privateApp+path, http.StatusSeeOther)
}

func TestEmailMFA(t *testing.T) {
	service, app := fixture(t, true)
	if err := service.createFirstUser("owner@example.test", "a-long-test-password"); err != nil {
		t.Fatal(err)
	}
	var code string
	app.OnMailerRecordOTPSend().BindFunc(func(e *core.MailerRecordEvent) error {
		code, _ = e.Meta["password"].(string)
		return nil
	})
	b := newBrowser(t, service)
	login := splitPage(t, b.get(workspace+"/login", http.StatusOK), "login")
	b.post(workspace+"/login", workspace, url.Values{"csrf": {login[1]}, "email": {"owner@example.test"}, "password": {"a-long-test-password"}}, http.StatusSeeOther)
	if len(code) != 8 {
		t.Fatalf("expected an eight-digit code, got %q", code)
	}
	b.get(workspace+"/", http.StatusSeeOther)
	form := url.Values{"csrf": {login[1]}, "code": {"invalid"}}
	b.post(workspace+"/mfa", workspace, form, http.StatusUnauthorized)
	form.Set("code", code)
	b.post(workspace+"/mfa", workspace, form, http.StatusSeeOther)
	b.get(workspace+"/", http.StatusOK)
	b.post(workspace+"/mfa", workspace, form, http.StatusSeeOther)
}

func TestTrustedUserProvisioningAndRecovery(t *testing.T) {
	service, app := fixture(t, false)
	app.Settings().SMTP.Enabled = true
	app.Settings().Meta.AppURL = workspace
	if err := service.createFirstUser("owner@example.test", "a-long-test-password"); err != nil {
		t.Fatal(err)
	}
	b := newBrowser(t, service)
	b.get(workspace+"/users/new", http.StatusSeeOther)
	login := splitPage(t, b.get(workspace+"/login", http.StatusOK), "login")
	b.post(workspace+"/login", workspace, url.Values{
		"csrf": {login[1]}, "email": {"owner@example.test"}, "password": {"a-long-test-password"},
	}, http.StatusSeeOther)
	userPage := splitPage(t, b.get(workspace+"/users/new", http.StatusOK), "user")
	b.post(workspace+"/users/new", workspace, url.Values{
		"csrf": {userPage[1]}, "email": {"member@example.test"}, "password": {"another-long-test-password"},
	}, http.StatusSeeOther)

	member := newBrowser(t, service)
	login = splitPage(t, member.get(workspace+"/login", http.StatusOK), "login")
	member.post(workspace+"/login", workspace, url.Values{
		"csrf": {login[1]}, "email": {"member@example.test"}, "password": {"another-long-test-password"},
	}, http.StatusSeeOther)
	member.get(workspace+"/users/new", http.StatusOK)

	resetLink := make(chan string, 1)
	app.OnMailerRecordPasswordResetSend().BindFunc(func(e *core.MailerRecordEvent) error {
		token, _ := e.Meta["token"].(string)
		link := workspace + "/reset-password?token=" + token
		if token == "" || !strings.Contains(e.Message.HTML, link) {
			resetLink <- ""
		} else {
			resetLink <- link
		}
		return nil
	})
	recovery := newBrowser(t, service)
	form := splitPage(t, recovery.get(workspace+"/recover", http.StatusOK), "recover")
	recovery.post(workspace+"/recover", workspace, url.Values{"csrf": {form[1]}, "email": {"member@example.test"}}, http.StatusOK)
	var link string
	select {
	case link = <-resetLink:
	case <-time.After(5 * time.Second):
		t.Fatal("no password reset email was generated")
	}
	if link == "" {
		t.Fatal("incorrect link in password reset email")
	}
	parsed, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	reset := splitPage(t, recovery.get(link, http.StatusOK), "reset")
	password := "replacement-test-password"
	values := url.Values{
		"csrf": {reset[1]}, "password": {password}, "confirm": {password}, "token": {parsed.Query().Get("token")},
	}
	recovery.post(workspace+"/reset-password", workspace, values, http.StatusSeeOther)
	member.get(workspace+"/", http.StatusSeeOther)
	recovery.post(workspace+"/reset-password", workspace, values, http.StatusBadRequest)
	login = splitPage(t, recovery.get(workspace+"/login", http.StatusOK), "login")
	recovery.post(workspace+"/login", workspace, url.Values{
		"csrf": {login[1]}, "email": {"member@example.test"}, "password": {password},
	}, http.StatusSeeOther)
}
