package access

import (
	"crypto/rand"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const requestTTL = 15 * time.Minute
const handoffTTL = time.Minute

func (s *Service) beginHandoff(w http.ResponseWriter, r *http.Request, appID, returnTo string) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Frame-Options", "DENY")
	browser := s.cookie(r, "sso")
	if len(browser) != len(rand.Text()) {
		browser = rand.Text()
	}
	request := s.requests.put(ticket{
		appID: appID, slug: s.origins.appSlug(strings.ToLower(r.Host)),
		browser: browser, returnTo: returnTo, expires: time.Now().Add(requestTTL),
	})
	if request == "" {
		http.Error(w, "Sign-in service is busy", http.StatusServiceUnavailable)
		return
	}
	s.setCookie(w, "sso", browser, requestTTL)
	http.Redirect(w, r, s.config.Origin+"/authorize?request="+url.QueryEscape(request), http.StatusSeeOther)
}

func (s *Service) finishSignIn(w http.ResponseWriter, r *http.Request, request string) {
	if request == "" {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	auth := authContext(r)
	entry, found := s.requests.take(request, func(ticket) bool { return auth.record != nil })
	if !found {
		http.Error(w, "This sign-in request has expired. Reopen the app and try again.", http.StatusBadRequest)
		return
	}
	if auth.record == nil {
		http.Redirect(w, r, "/login?request="+url.QueryEscape(request), http.StatusSeeOther)
		return
	}
	app, ok := s.routes.Lookup(entry.slug)
	if !ok || app.ID != entry.appID {
		http.NotFound(w, r)
		return
	}
	entry.expires = time.Now().Add(handoffTTL)
	entry.parent = auth.workspaceKey
	code := s.handoffs.put(entry)
	if code == "" {
		http.Error(w, "Sign-in service is busy", http.StatusServiceUnavailable)
		return
	}
	http.Redirect(w, r, s.AppURL(entry.slug)+callbackPath+"?code="+url.QueryEscape(code), http.StatusSeeOther)
}

func (s *Service) completeHandoff(w http.ResponseWriter, r *http.Request, appID string) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Frame-Options", "DENY")
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	browser := s.cookie(r, "sso")
	slug := s.origins.appSlug(strings.ToLower(r.Host))
	bound := func(entry ticket) bool {
		return entry.appID == appID && entry.slug == slug && matches(entry.browser, browser)
	}
	entry, found := s.handoffs.take(r.URL.Query().Get("code"), bound)
	if !found || !bound(entry) {
		http.Error(w, "This sign-in code is invalid or expired. Reopen the app and try again.", http.StatusBadRequest)
		return
	}
	user, workspace := s.workspaceUser(entry.parent)
	if user == nil {
		http.Error(w, "Your workspace session has expired. Reopen the app and sign in again.", http.StatusUnauthorized)
		return
	}
	key := s.appSessions.put(ticket{
		appID: appID, parent: entry.parent, csrf: rand.Text(), expires: workspace.expires,
	})
	if key == "" {
		http.Error(w, "Sign-in service is busy", http.StatusServiceUnavailable)
		return
	}
	previousKey := s.cookie(r, "app")
	s.appSessions.take(previousKey, func(previous ticket) bool { return previous.appID == appID })
	s.setCookie(w, "app", key, time.Until(workspace.expires))
	http.Redirect(w, r, entry.returnTo, http.StatusSeeOther)
}
