package access

import (
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/mails"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"
)

type pageData struct {
	Mode           string
	Title          string
	CSRF           string
	Request        string
	ResetToken     string
	ContinueURL    string
	ProtectedSetup bool
	Recovery       bool
	Error          string
	Notice         string
}

func (s *Service) render(w http.ResponseWriter, r *http.Request, status int, data pageData) {
	data.CSRF = CSRF(r)
	if data.CSRF == "" {
		data.CSRF = s.cookie(r, "form")
		if len(data.CSRF) != len(rand.Text()) {
			data.CSRF = rand.Text()
			s.setCookie(w, "form", data.CSRF, requestTTL)
		}
	}
	data.ProtectedSetup = s.setupProtected()
	data.Recovery = s.app.Settings().SMTP.Enabled
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := s.page.Execute(w, data); err != nil {
		s.app.Logger().Error("Rendering authentication page failed", "error", err)
	}
}

func readForm(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return false
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, HEAD, POST")
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form", http.StatusBadRequest)
		return false
	}
	return true
}

func checkMutation(w http.ResponseWriter, r *http.Request) bool {
	if !ValidMutation(r) {
		http.Error(w, "Invalid request origin or CSRF token", http.StatusForbidden)
		return false
	}
	return true
}

func (s *Service) checkForm(w http.ResponseWriter, r *http.Request) bool {
	if User(r) != nil {
		return checkMutation(w, r)
	}
	if !sameOrigin(r, s.config.Origin) || !matches(s.cookie(r, "form"), r.PostFormValue("csrf")) {
		http.Error(w, "Invalid request origin or CSRF token", http.StatusForbidden)
		return false
	}
	return true
}

func (s *Service) setupProtected() bool {
	return s.config.SetupToken != "" || s.origins.secure
}

func (s *Service) setup(w http.ResponseWriter, r *http.Request) {
	count, err := s.app.CountRecords(s.users)
	if err != nil {
		http.Error(w, "Setup is unavailable", http.StatusServiceUnavailable)
		return
	}
	if count > 0 {
		http.NotFound(w, r)
		return
	}
	if s.setupProtected() && s.config.SetupToken == "" {
		http.Error(w, "Set TINYAPPYARD_SETUP_TOKEN on the server to enable initial setup.", http.StatusServiceUnavailable)
		return
	}
	if !s.setupProtected() && !net.ParseIP(remoteHost(r)).IsLoopback() {
		http.Error(w, "Initial setup requires a loopback connection or a setup token.", http.StatusForbidden)
		return
	}
	data := pageData{Mode: "setup", Title: "Set up TinyAppYard", Request: r.URL.Query().Get("request")}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		s.render(w, r, http.StatusOK, data)
		return
	}
	if !readForm(w, r) || !s.checkForm(w, r) {
		return
	}
	if !s.rate.allow("setup:"+remoteHost(r), 12, 5*time.Minute) {
		http.Error(w, "Too many setup attempts", http.StatusTooManyRequests)
		return
	}
	data.Request = r.PostFormValue("request")
	if s.setupProtected() && !matches(s.config.SetupToken, r.PostFormValue("setupToken")) {
		data.Error = "The setup token did not match."
		s.render(w, r, http.StatusForbidden, data)
		return
	}

	err = s.createFirstUser(r.PostFormValue("email"), r.PostFormValue("password"))
	if errors.Is(err, errSetupComplete) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		data.Error = "Enter a valid email address and a password of at least 12 characters."
		s.render(w, r, http.StatusBadRequest, data)
		return
	}
	s.redirectLogin(w, r, data.Request)
}

var errSetupComplete = errors.New("workspace setup already complete")

func (s *Service) createFirstUser(email, password string) error {
	s.setupMu.Lock()
	defer s.setupMu.Unlock()
	return s.app.RunInTransaction(func(tx core.App) error {
		count, err := tx.CountRecords(s.users)
		if err != nil {
			return err
		}
		if count > 0 {
			return errSetupComplete
		}
		return s.createUser(tx, email, password)
	})
}

func (s *Service) createUser(app core.App, email, password string) error {
	if len(password) < 12 || len(password) > 72 {
		return fmt.Errorf("invalid password length")
	}
	user := core.NewRecord(s.users)
	user.SetEmail(strings.ToLower(strings.TrimSpace(email)))
	user.SetPassword(password)
	return app.Save(user)
}

func (s *Service) addUser(w http.ResponseWriter, r *http.Request) {
	data := pageData{Mode: "user", Title: "Add a trusted user"}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		s.render(w, r, http.StatusOK, data)
		return
	}
	if !readForm(w, r) || !checkMutation(w, r) {
		return
	}
	if err := s.createUser(s.app, r.PostFormValue("email"), r.PostFormValue("password")); err != nil {
		data.Error = "Use an unused email address and a password of at least 12 characters."
		s.render(w, r, http.StatusBadRequest, data)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func remoteHost(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil {
		return host
	}
	return r.RemoteAddr
}

func (s *Service) redirectLogin(w http.ResponseWriter, r *http.Request, request string) {
	path := "/login"
	if request != "" {
		path += "?request=" + url.QueryEscape(request)
	}
	http.Redirect(w, r, path, http.StatusSeeOther)
}

func (s *Service) login(w http.ResponseWriter, r *http.Request) {
	count, err := s.app.CountRecords(s.users)
	if err != nil {
		http.Error(w, "Sign in is unavailable", http.StatusServiceUnavailable)
		return
	}
	if count == 0 {
		http.Redirect(w, r, "/setup?request="+url.QueryEscape(r.URL.Query().Get("request")), http.StatusSeeOther)
		return
	}
	data := pageData{Mode: "login", Title: "Sign in", Request: r.URL.Query().Get("request")}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		if User(r) != nil {
			s.finishSignIn(w, r, data.Request)
			return
		}
		s.render(w, r, http.StatusOK, data)
		return
	}
	if !readForm(w, r) || !s.checkForm(w, r) {
		return
	}
	email := strings.ToLower(strings.TrimSpace(r.PostFormValue("email")))
	data.Request = r.PostFormValue("request")
	if !s.rate.allow("login-ip:"+remoteHost(r), 50, 5*time.Minute) || !s.rate.allow("login-email:"+email, 10, 5*time.Minute) {
		data.Error = "Too many sign-in attempts. Try again in a few minutes."
		s.render(w, r, http.StatusTooManyRequests, data)
		return
	}
	user, err := s.app.FindAuthRecordByEmail(s.users, email)
	checkUser := s.dummyUser
	if err == nil {
		checkUser = user
	}
	valid := checkUser.ValidatePassword(r.PostFormValue("password"))
	if err != nil || !valid {
		data.Error = "The email or password did not match."
		s.render(w, r, http.StatusUnauthorized, data)
		return
	}
	if s.config.MFA {
		s.beginMFA(w, r, user, data.Request)
		return
	}
	s.completeLogin(w, r, user, data.Request)
}

func (s *Service) completeLogin(w http.ResponseWriter, r *http.Request, user *core.Record, request string) {
	if !s.newWorkspace(w, r, user) {
		http.Error(w, "Sign-in service is busy", http.StatusServiceUnavailable)
		return
	}
	if request != "" {
		http.Redirect(w, r, "/continue?request="+url.QueryEscape(request), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// End the form navigation on the management origin before starting the
// cross-origin handoff. Browsers can apply form-action to all POST redirects.
func (s *Service) continueSignIn(w http.ResponseWriter, r *http.Request) {
	if !requireRead(w, r) {
		return
	}
	request := r.URL.Query().Get("request")
	if User(r) == nil {
		s.redirectLogin(w, r, request)
		return
	}
	if _, found := s.requests.get(request); !found {
		http.Error(w, "This sign-in request has expired. Reopen the app and try again.", http.StatusBadRequest)
		return
	}
	s.render(w, r, http.StatusOK, pageData{
		Mode: "continue", Title: "Opening your app", ContinueURL: "/authorize?request=" + url.QueryEscape(request),
	})
}

const otpTTL = 5 * time.Minute

func (s *Service) beginMFA(w http.ResponseWriter, r *http.Request, user *core.Record, request string) {
	code := security.RandomStringWithAlphabet(8, "0123456789")
	otp := core.NewOTP(s.app)
	otp.SetCollectionRef(user.Collection().Id)
	otp.SetRecordRef(user.Id)
	otp.SetPassword(code)
	if err := s.app.Save(otp); err != nil {
		http.Error(w, "Could not issue a sign-in code", http.StatusServiceUnavailable)
		return
	}
	key := s.otp.put(ticket{
		otpID: otp.Id, userID: user.Id, browser: s.cookie(r, "form"), returnTo: request, expires: time.Now().Add(otpTTL),
	})
	if key == "" {
		_ = s.app.Delete(otp)
		http.Error(w, "Sign-in service is busy", http.StatusServiceUnavailable)
		return
	}
	if err := mails.SendRecordOTP(s.app, user, otp.Id, code); err != nil {
		s.otp.remove(key)
		_ = s.app.Delete(otp)
		s.app.Logger().Error("Sign-in code delivery failed")
		http.Error(w, "Could not deliver a sign-in code", http.StatusServiceUnavailable)
		return
	}
	s.otp.remove(s.cookie(r, "mfa"))
	s.setCookie(w, "mfa", key, otpTTL)
	http.Redirect(w, r, "/mfa", http.StatusSeeOther)
}

func (s *Service) verifyMFA(w http.ResponseWriter, r *http.Request) {
	key := s.cookie(r, "mfa")
	entry, found := s.otp.get(key)
	if !s.config.MFA || !found || !matches(entry.browser, s.cookie(r, "form")) {
		s.redirectLogin(w, r, entry.returnTo)
		return
	}
	data := pageData{Mode: "mfa", Title: "Enter your sign-in code"}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		s.render(w, r, http.StatusOK, data)
		return
	}
	if !readForm(w, r) || !s.checkForm(w, r) {
		return
	}
	if !s.rate.allow("otp:"+entry.userID, 5, otpTTL) {
		s.otp.remove(key)
		http.Error(w, "Too many attempts. Sign in again in a few minutes.", http.StatusTooManyRequests)
		return
	}
	var user *core.Record
	err := s.app.RunInTransaction(func(tx core.App) error {
		otp, err := tx.FindOTPById(entry.otpID)
		if err != nil || otp.RecordRef() != entry.userID || otp.CollectionRef() != s.users.Id ||
			otp.HasExpired(otpTTL) || !otp.ValidatePassword(strings.TrimSpace(r.PostFormValue("code"))) {
			return fmt.Errorf("invalid code")
		}
		user, err = tx.FindRecordById(s.users, entry.userID)
		if err != nil {
			return err
		}
		return tx.Delete(otp)
	})
	if err != nil {
		data.Error = "The code did not match or has expired."
		s.render(w, r, http.StatusUnauthorized, data)
		return
	}
	if _, found := s.otp.take(key, func(ticket) bool { return true }); !found {
		http.Error(w, "Sign-in code expired", http.StatusUnauthorized)
		return
	}
	s.setCookie(w, "mfa", "", -1)
	s.completeLogin(w, r, user, entry.returnTo)
}

func (s *Service) recover(w http.ResponseWriter, r *http.Request) {
	if !s.app.Settings().SMTP.Enabled {
		http.NotFound(w, r)
		return
	}
	data := pageData{Mode: "recover", Title: "Reset your password"}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		s.render(w, r, http.StatusOK, data)
		return
	}
	if !readForm(w, r) || !s.checkForm(w, r) {
		return
	}
	email := strings.ToLower(strings.TrimSpace(r.PostFormValue("email")))
	if !s.rate.allow("recover-ip:"+remoteHost(r), 10, 5*time.Minute) {
		http.Error(w, "Too many recovery attempts", http.StatusTooManyRequests)
		return
	}
	if s.rate.allow("recover-email:"+email, 2, 5*time.Minute) {
		if user, err := s.app.FindAuthRecordByEmail(s.users, email); err == nil {
			go func() {
				if err := mails.SendRecordPasswordReset(s.app, user); err != nil {
					s.app.Logger().Error("Password reset email delivery failed")
				}
			}()
		}
	}
	data.Notice = "If the address belongs to a workspace account, you’ll receive a reset link."
	s.render(w, r, http.StatusOK, data)
}

func (s *Service) resetPassword(w http.ResponseWriter, r *http.Request) {
	if !s.app.Settings().SMTP.Enabled {
		http.NotFound(w, r)
		return
	}
	data := pageData{Mode: "reset", Title: "Choose a new password", ResetToken: r.URL.Query().Get("token")}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		s.render(w, r, http.StatusOK, data)
		return
	}
	if !readForm(w, r) || !s.checkForm(w, r) {
		return
	}
	if !s.rate.allow("reset:"+remoteHost(r), 15, 5*time.Minute) {
		http.Error(w, "Too many reset attempts", http.StatusTooManyRequests)
		return
	}
	data.ResetToken = r.PostFormValue("token")
	password := r.PostFormValue("password")
	if len(password) < 12 || len(password) > 72 || password != r.PostFormValue("confirm") {
		data.Error = "Use matching passwords of at least 12 characters."
		s.render(w, r, http.StatusBadRequest, data)
		return
	}
	err := s.app.RunInTransaction(func(tx core.App) error {
		record, err := tx.FindAuthRecordByToken(data.ResetToken, core.TokenTypePasswordReset)
		if err != nil || record.Collection().Id != s.users.Id {
			return fmt.Errorf("invalid reset token")
		}
		record.SetPassword(password)
		return tx.Save(record)
	})
	if err != nil {
		data.Error = "This reset link is invalid or has expired."
		s.render(w, r, http.StatusBadRequest, data)
		return
	}
	s.workspaces.remove(authContext(r).workspaceKey)
	s.setCookie(w, "workspace", "", -1)
	s.redirectLogin(w, r, "")
}
