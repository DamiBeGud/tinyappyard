package access

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

var label = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)

type Config struct {
	Origin     string
	AppDomain  string
	SetupToken string
	MFA        bool
}

type origins struct {
	manage *url.URL
	domain string
	secure bool
}

func (c Config) origins() (origins, error) {
	parsed, err := url.Parse(c.Origin)
	if err != nil || parsed.Host == "" || parsed.String() != c.Origin || parsed.User != nil ||
		parsed.Opaque != "" || parsed.Path != "" || parsed.RawQuery != "" ||
		parsed.ForceQuery || parsed.Fragment != "" || (parsed.Scheme != "https" && parsed.Scheme != "http") {
		return origins{}, fmt.Errorf("invalid management origin %q", c.Origin)
	}
	host := parsed.Hostname()
	if parsed.Host != strings.ToLower(parsed.Host) || (!validDomain(host) && net.ParseIP(host) == nil) {
		return origins{}, fmt.Errorf("invalid management hostname")
	}
	if strings.HasSuffix(parsed.Host, ":") {
		return origins{}, fmt.Errorf("invalid management port")
	}
	if port := parsed.Port(); port != "" {
		number, err := strconv.Atoi(port)
		if err != nil || number < 1 || number > 65535 || strconv.Itoa(number) != port ||
			(parsed.Scheme == "http" && number == 80) || (parsed.Scheme == "https" && number == 443) {
			return origins{}, fmt.Errorf("invalid or default management port")
		}
	}
	if !validDomain(c.AppDomain) || !strings.Contains(c.AppDomain, ".") || net.ParseIP(c.AppDomain) != nil ||
		host == c.AppDomain || strings.HasSuffix(host, "."+c.AppDomain) {
		return origins{}, fmt.Errorf("invalid application domain")
	}
	if parsed.Scheme == "http" && (!loopbackHost(host) || !strings.HasSuffix(c.AppDomain, ".localhost")) {
		return origins{}, fmt.Errorf("HTTP origins are supported only on loopback")
	}
	return origins{manage: parsed, domain: c.AppDomain, secure: parsed.Scheme == "https"}, nil
}

func loopbackHost(host string) bool {
	return host == "localhost" || strings.HasSuffix(host, ".localhost") || net.ParseIP(host).IsLoopback()
}

func validDomain(host string) bool {
	if host == "" || len(host) > 253 {
		return false
	}
	for part := range strings.SplitSeq(host, ".") {
		if !label.MatchString(part) {
			return false
		}
	}
	return true
}

func (o origins) appOrigin(slug string) string {
	host := slug + "." + o.domain
	if port := o.manage.Port(); port != "" {
		host = net.JoinHostPort(host, port)
	}
	return o.manage.Scheme + "://" + host
}

func (o origins) appSlug(authority string) string {
	host := authority
	if port := o.manage.Port(); port != "" {
		var actual string
		var err error
		host, actual, err = net.SplitHostPort(authority)
		if err != nil || actual != port {
			return ""
		}
	}
	slug, ok := strings.CutSuffix(host, "."+o.domain)
	if !ok || !label.MatchString(slug) {
		return ""
	}
	return slug
}

// ConfigureEmail makes the deployment settings available to PocketBase mail helpers.
func ConfigureEmail(app core.App, origin string) error {
	settings := app.Settings()
	settings.Meta.AppName = "TinyAppYard"
	settings.Meta.AppURL = origin
	if from := os.Getenv("TINYAPPYARD_MAIL_FROM"); from != "" {
		settings.Meta.SenderAddress = from
	}
	if host := os.Getenv("TINYAPPYARD_SMTP_HOST"); host != "" {
		settings.SMTP.Enabled = true
		settings.SMTP.Host = host
		settings.SMTP.Port = 587
		settings.SMTP.Username = os.Getenv("TINYAPPYARD_SMTP_USERNAME")
		settings.SMTP.Password = os.Getenv("TINYAPPYARD_SMTP_PASSWORD")
		settings.SMTP.TLS = false
		if raw := os.Getenv("TINYAPPYARD_SMTP_PORT"); raw != "" {
			port, err := strconv.Atoi(raw)
			if err != nil || port < 1 || port > 65535 {
				return fmt.Errorf("invalid TINYAPPYARD_SMTP_PORT")
			}
			settings.SMTP.Port = port
		}
		if raw := os.Getenv("TINYAPPYARD_SMTP_TLS"); raw != "" {
			enabled, err := strconv.ParseBool(raw)
			if err != nil {
				return fmt.Errorf("invalid TINYAPPYARD_SMTP_TLS")
			}
			settings.SMTP.TLS = enabled
		}
	}
	return nil
}
