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
