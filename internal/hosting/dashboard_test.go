package hosting

import (
	"bytes"
	"html/template"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/DamiBeGud/tinyappyard/internal/access"
)

func TestDashboardPublishesPublicHTML(t *testing.T) {
	s := testHosting(t)
	const origin = "https://yard.example.test"
	dashboard := http.NewServeMux()
	renderer := template.Must(template.New("fixture").Parse(`<input name="csrf" value="{{.CSRF}}">`))
	gate, err := access.New(s.app, access.Config{Origin: origin, AppDomain: "apps.example.test", SetupToken: "initial-test-token"}, renderer, access.Routes{
		Management: dashboard,
		Lookup: func(slug string) (access.HostedApp, bool) {
			a, err := s.Lookup(slug)
			if err != nil || !a.Enabled {
				return access.HostedApp{}, false
			}
			return access.HostedApp{
				ID: a.ID, Public: a.Public,
				Assets: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { s.ServeAssets(w, r, a) }),
			}, true
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	s.RegisterDashboard(dashboard, gate.AppURL)
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	request := func(r *http.Request, code int) *httptest.ResponseRecorder {
		t.Helper()
		for _, cookie := range jar.Cookies(r.URL) {
			r.AddCookie(cookie)
		}
		if r.Method == http.MethodPost {
			r.Header.Set("Origin", origin)
		}
		response := httptest.NewRecorder()
		gate.ServeHTTP(response, r)
		jar.SetCookies(r.URL, response.Result().Cookies())
		if response.Code != code {
			t.Fatalf("%s %s: got %d, want %d\n%s", r.Method, r.URL, response.Code, code, response.Body)
		}
		return response
	}
	csrf := func(page *httptest.ResponseRecorder) string {
		t.Helper()
		match := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindStringSubmatch(page.Body.String())
		if len(match) != 2 {
			t.Fatalf("missing csrf token: %s", page.Body)
		}
		return match[1]
	}
	post := func(path string, form url.Values, code int) {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, origin+path, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		request(r, code)
	}
	page := request(httptest.NewRequest(http.MethodGet, origin+"/setup", nil), http.StatusOK)
	credentials := url.Values{"csrf": {csrf(page)}, "setupToken": {"initial-test-token"}, "email": {"owner@example.test"}, "password": {"a-long-test-password"}}
	post("/setup", credentials, http.StatusSeeOther)
	page = request(httptest.NewRequest(http.MethodGet, origin+"/login", nil), http.StatusOK)
	credentials.Set("csrf", csrf(page))
	post("/login", credentials, http.StatusSeeOther)
	page = request(httptest.NewRequest(http.MethodGet, origin+"/apps/new", nil), http.StatusOK)
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for key, value := range map[string]string{"csrf": csrf(page), "name": "Portfolio", "slug": "portfolio", "public": "on"} {
		if err := writer.WriteField(key, value); err != nil {
			t.Fatal(err)
		}
	}
	html, err := writer.CreateFormFile("build", "home.html")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := html.Write([]byte("<h1>My portfolio</h1>")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	upload := httptest.NewRequest(http.MethodPost, origin+"/apps/new", &body)
	upload.Header.Set("Content-Type", writer.FormDataContentType())
	result := request(upload, http.StatusSeeOther)
	request(httptest.NewRequest(http.MethodGet, origin+result.Header().Get("Location"), nil), http.StatusOK)
	page = request(httptest.NewRequest(http.MethodGet, origin+"/", nil), http.StatusOK)
	if !strings.Contains(page.Body.String(), "Portfolio") {
		t.Fatal("published app missing from dashboard")
	}
	result = httptest.NewRecorder()
	gate.ServeHTTP(result, httptest.NewRequest(http.MethodGet, gate.AppURL("portfolio"), nil))
	if result.Code != http.StatusOK || result.Body.String() != "<h1>My portfolio</h1>" {
		t.Fatalf("anonymous visit: %d %q", result.Code, result.Body)
	}
}
