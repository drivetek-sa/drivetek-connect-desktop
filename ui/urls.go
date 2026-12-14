package ui

import (
	"net/url"
	"strings"

	"github.com/t1nk333r/drivetek-connect-desktop/api"
)

// normalizeURL trims spaces and trailing slashes and adds https:// when no protocol is given.
func normalizeURL(u string) string {
	u = strings.TrimSpace(u)
	if u == "" {
		return u
	}
	u = strings.TrimRight(u, "/")
	if l := strings.ToLower(u); !strings.HasPrefix(l, "http://") && !strings.HasPrefix(l, "https://") {
		u = "https://" + u
	}
	return u
}

// loginServerError is the message the add-account sheet shows for a server
// address it won't sign in to, or "" when the address is fine. Plain http://
// is refused unless the server is on this computer, so the session and the
// tunnel's secret never cross the network unencrypted.
func loginServerError(hostname string) string {
	if err := api.ValidateServerURL(hostname); err != nil {
		return err.Error()
	}
	return ""
}

// redactURLForLog returns u without its query, fragment or user info, for
// logs: the sign-in page's query carries the device code (which can take the
// session until it is approved) and the account's email.
func redactURLForLog(u string) string {
	parsed, err := url.Parse(u)
	if err != nil || parsed.Scheme == "" {
		return "<url>"
	}
	r := parsed.Scheme + "://" + parsed.Host + parsed.EscapedPath()
	if parsed.RawQuery != "" || parsed.Fragment != "" || parsed.User != nil {
		r += " (query omitted)"
	}
	return r
}

// appendAuthPathToURL appends the authPath query param to baseURL when authPath is non-empty.
func appendAuthPathToURL(baseURL string, authPath string) string {
	authPath = strings.TrimSpace(authPath)
	if authPath == "" {
		return baseURL
	}
	sep := "?"
	if strings.Contains(baseURL, "?") {
		sep = "&"
	}
	return baseURL + sep + "authPath=" + url.QueryEscape(authPath)
}
