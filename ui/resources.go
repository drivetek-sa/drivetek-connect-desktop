package ui

import (
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/fosrl/newt/logger"
	"github.com/t1nk333r/drivetek-connect-desktop/api"
	"github.com/t1nk333r/drivetek-connect-desktop/config"
	"github.com/t1nk333r/drivetek-connect-desktop/tunnel"
)

// The tray popup's Resources section lists the private resources the user can
// reach in the current org, like the macOS menu (PrivateResourcesSection.swift).
// Orgs can hold thousands of resources, each on thousands of sites, so search
// and paging run on the server through the launcher API: the popup asks for one
// page at a time (ResourcesService.List) and keeps the list itself. Resources
// listed here are remembered by key so the popup's actions (open, copy, exit
// node) can refer to them by ID, like every other menu item.

const (
	resourcesPageSize = 25
	// resourcesMaxPagesPerLoad bounds the pages fetched for one load when a
	// server that can't filter by type returns pages of public resources only.
	resourcesMaxPagesPerLoad = 10
	// resourcesMaxListedSites is how many sites a resource's details list.
	resourcesMaxListedSites = 10
	// resourcesCacheLimit bounds the remembered resources; past it the cache
	// starts over, and actions on rows loaded before then are ignored.
	resourcesCacheLimit = 5000
)

// Menu item ID prefixes for resource actions, each followed by the resource's key.
const (
	menuPrefixResourceOpen        = "resource.open:"
	menuPrefixResourceCopyAddress = "resource.copyAddress:"
	menuPrefixResourceCopySSH     = "resource.copySSH:"
	menuPrefixResourceExitNode    = "resource.exitNode:"
)

// ResourceSite is a site serving a resource, as its details list it.
type ResourceSite struct {
	Name   string `json:"name"`
	Online bool   `json:"online"`
}

// ResourceRow is a private resource as the tray popup shows it.
type ResourceRow struct {
	Key       string `json:"key"`
	Name      string `json:"name"`
	Mode      string `json:"mode"`
	ModeLabel string `json:"modeLabel"`
	// Address is what to show for how to reach it, or "" when there's none.
	Address string   `json:"address"`
	Labels  []string `json:"labels"`
	// Sites are the first few, online first; SiteCount and OnlineSiteCount count all.
	Sites           []ResourceSite `json:"sites"`
	SiteCount       int            `json:"siteCount"`
	OnlineSiteCount int            `json:"onlineSiteCount"`
	CanOpen         bool           `json:"canOpen"`
	CanCopyAddress  bool           `json:"canCopyAddress"`
	CanCopySSH      bool           `json:"canCopySsh"`
	// ExitNodeID is the site resource ID when this is an exit node, else 0.
	ExitNodeID int `json:"exitNodeId"`
}

// ResourcesPage is the answer to one load of the Resources section.
type ResourcesPage struct {
	// Scope is the org, user and server the page belongs to. The popup drops
	// pages for a scope other than the menu's.
	Scope string        `json:"scope"`
	Items []ResourceRow `json:"items"`
	// NextPage is the page to ask for to continue, when HasMore.
	NextPage int  `json:"nextPage"`
	HasMore  bool `json:"hasMore"`
	// Error is set when the load failed for a reason worth showing.
	Error string `json:"error"`
}

var (
	resourcesMu sync.Mutex
	// resourcesCacheScope is the scope resourcesCache belongs to.
	resourcesCacheScope string
	resourcesCache      = map[string]api.LauncherResource{}
	// resourcesUnsupportedScope is a scope whose server has no launcher API,
	// so the section is hidden for it.
	resourcesUnsupportedScope string
)

// currentResourcesScope identifies the current org on the current server as
// seen by the active user, or "" when no resources can be listed: org IDs are
// only unique per server, and each user sees their own resources.
func currentResourcesScope() string {
	if authManager == nil || apiClient == nil || accountManager == nil {
		return ""
	}
	if !authManager.IsAuthenticated() || authManager.SessionExpired() {
		return ""
	}
	org := authManager.CurrentOrg()
	active, err := accountManager.ActiveAccount()
	if org == nil || org.Id == "" || err != nil || active == nil {
		return ""
	}
	return apiClient.CurrentBaseURL() + "|" + active.UserID + "|" + org.Id
}

// resourcesSupported reports whether the scope's server has the launcher API,
// as far as is known.
func resourcesSupported(scope string) bool {
	resourcesMu.Lock()
	defer resourcesMu.Unlock()
	return scope == "" || scope != resourcesUnsupportedScope
}

// listResources loads one page of the current org's private resources matching
// query, starting at page. Servers that can't filter by type may return pages
// holding only public resources; those are skipped, within reason.
func listResources(query string, page int) ResourcesPage {
	scope := currentResourcesScope()
	result := ResourcesPage{Scope: scope, Items: []ResourceRow{}}
	if scope == "" {
		return result
	}
	// Read once: the org can change (or go) while loading, and the scope
	// check below catches that.
	org := authManager.CurrentOrg()
	if org == nil || !strings.HasSuffix(scope, "|"+org.Id) {
		return ResourcesPage{Scope: currentResourcesScope(), Items: []ResourceRow{}}
	}
	if page < 1 {
		page = 1
	}

	var collected []api.LauncherResource
	more := false
	var failure error
	for i := 0; i < resourcesMaxPagesPerLoad; i++ {
		resp, err := apiClient.ListLauncherPrivateResources(org.Id, query, page, resourcesPageSize)
		if err != nil {
			failure = err
			break
		}
		collected = append(collected, resp.Resources...)
		more = resp.Pagination.HasMore()
		page++
		if len(collected) > 0 || !more {
			break
		}
	}

	// The org, user or server changed while loading; the popup will reload.
	if currentResourcesScope() != scope {
		return ResourcesPage{Scope: currentResourcesScope(), Items: []ResourceRow{}}
	}

	if failure != nil && len(collected) == 0 {
		var apiErr *api.APIError
		switch {
		case errors.As(failure, &apiErr) && apiErr.RequiresReauthentication():
			// Logging in again is the fix, so ask for that rather than showing an
			// error. The section hides while the account is locked.
			logger.Info("Resources: session no longer accepted; asking to log in again")
			authManager.MarkSessionExpired()
			publish()
			return ResourcesPage{Scope: "", Items: []ResourceRow{}}
		case errors.As(failure, &apiErr) && apiErr.Status == 404:
			// The server has no launcher API: hide the section.
			resourcesMu.Lock()
			resourcesUnsupportedScope = scope
			resourcesMu.Unlock()
			publish()
			return result
		}
		logger.Debug("Resources: failed to list: %v", failure)
		result.Error = failure.Error()
		return result
	}

	rememberResources(scope, collected)
	for _, r := range collected {
		result.Items = append(result.Items, resourceRow(r))
	}
	result.NextPage = page
	result.HasMore = more
	return result
}

// refreshResources drops the server's cached launcher results (kept up to a
// minute) so the reload that follows shows recent changes. Older servers may
// lack the endpoint; the reload still helps once their cache expires.
func refreshResources() {
	if currentResourcesScope() == "" {
		return
	}
	if org := authManager.CurrentOrg(); org != nil {
		if err := apiClient.InvalidateLauncherCache(org.Id); err != nil {
			logger.Debug("Resources: could not drop the server's cached results: %v", err)
		}
	}
}

func rememberResources(scope string, items []api.LauncherResource) {
	resourcesMu.Lock()
	defer resourcesMu.Unlock()
	if scope != resourcesCacheScope || len(resourcesCache)+len(items) > resourcesCacheLimit {
		resourcesCache = map[string]api.LauncherResource{}
		resourcesCacheScope = scope
	}
	for _, r := range items {
		resourcesCache[r.Key] = r
	}
}

// rememberedResource returns a resource listed for the current scope.
func rememberedResource(key string) (api.LauncherResource, bool) {
	scope := currentResourcesScope()
	resourcesMu.Lock()
	defer resourcesMu.Unlock()
	if scope == "" || scope != resourcesCacheScope {
		return api.LauncherResource{}, false
	}
	r, ok := resourcesCache[key]
	return r, ok
}

func setResourcesCollapsed(collapsed bool) {
	// Update applies the change to the config as it is when saved, so a
	// Settings save running at the same time can't undo it (or this undo it).
	if configManager != nil && !configManager.Update(func(cfg *config.Config) { cfg.ResourcesCollapsed = &collapsed }) {
		logger.Warn("Could not save whether the Resources section is collapsed")
	}
	publish()
}

// invokeResourceAction runs a resource row's action from the tray popup.
func invokeResourceAction(id string) {
	prefix, key := splitResourceAction(id)
	r, ok := rememberedResource(key)
	if !ok {
		logger.Warn("Resources: %q is no longer listed", key)
		return
	}
	switch prefix {
	case menuPrefixResourceOpen:
		if u := resourceBrowserURL(r); u != "" {
			openURL(u)
		}
	case menuPrefixResourceCopyAddress:
		if v := resourceCopyAddress(r); v != "" {
			app.Clipboard.SetText(v)
		}
	case menuPrefixResourceCopySSH:
		if cmd := resourceSSHCommand(r); cmd != "" {
			app.Clipboard.SetText(cmd)
		}
	case menuPrefixResourceExitNode:
		toggleResourceExitNode(r)
	}
}

func splitResourceAction(id string) (prefix, key string) {
	for _, p := range []string{menuPrefixResourceOpen, menuPrefixResourceCopyAddress, menuPrefixResourceCopySSH, menuPrefixResourceExitNode} {
		if strings.HasPrefix(id, p) {
			return p, strings.TrimPrefix(id, p)
		}
	}
	return "", ""
}

// isResourceAction reports whether id is a resource row's action.
func isResourceAction(id string) bool {
	p, _ := splitResourceAction(id)
	return p != ""
}

// toggleResourceExitNode routes all traffic through an exit node resource, or
// stops if it's the one in use. The org's exit node list is what the exit node
// menu connects with; the launcher's copy of the resource stands in only until
// that list has loaded.
func toggleResourceExitNode(r api.LauncherResource) {
	if authManager == nil || tunnelManager == nil || r.Mode != "gateway" || r.SiteResourceID == nil {
		return
	}
	org := authManager.CurrentOrg()
	if org == nil {
		return
	}
	id := *r.SiteResourceID
	if _, active := currentExitNodes(org.Id, tunnelManager.State() == tunnel.StateRunning); active == id {
		disableExitNode()
		return
	}
	gateway, ok := findExitNode(org.Id, id)
	if !ok {
		gateway = api.SiteResource{SiteResourceID: id, NiceID: r.NiceID, Name: r.Name, Mode: r.Mode, Enabled: r.Enabled}
		for _, s := range r.Sites {
			gateway.SiteIDs = append(gateway.SiteIDs, s.SiteID)
		}
	}
	selectExitNodeGateway(org.Id, gateway)
}

// resourceRow turns a launcher resource into what the popup shows.
func resourceRow(r api.LauncherResource) ResourceRow {
	row := ResourceRow{
		Key:            r.Key,
		Name:           r.Name,
		Mode:           r.Mode,
		ModeLabel:      resourceModeLabel(r.Mode),
		Address:        resourceAddress(r),
		Labels:         []string{},
		Sites:          []ResourceSite{},
		SiteCount:      len(r.Sites),
		CanOpen:        resourceBrowserURL(r) != "",
		CanCopyAddress: resourceCopyAddress(r) != "",
		CanCopySSH:     resourceSSHCommand(r) != "",
	}
	if r.Mode == "gateway" && r.SiteResourceID != nil {
		row.ExitNodeID = *r.SiteResourceID
	}
	for _, l := range r.Labels {
		row.Labels = append(row.Labels, l.Name)
	}
	sites := append([]api.LauncherSite(nil), r.Sites...)
	sort.SliceStable(sites, func(i, j int) bool {
		a, b := siteOnline(sites[i]), siteOnline(sites[j])
		if a != b {
			return a
		}
		return strings.ToLower(sites[i].Name) < strings.ToLower(sites[j].Name)
	})
	for i, s := range sites {
		if siteOnline(s) {
			row.OnlineSiteCount++
		}
		if i < resourcesMaxListedSites {
			row.Sites = append(row.Sites, ResourceSite{Name: s.Name, Online: siteOnline(s)})
		}
	}
	return row
}

func siteOnline(s api.LauncherSite) bool { return s.Online != nil && *s.Online }

// resourceAddress is the address to show. Exit nodes route all traffic, so they
// have no address of their own.
func resourceAddress(r api.LauncherResource) string {
	if r.Mode == "gateway" {
		return "Routes all traffic"
	}
	return r.AccessDisplay
}

// resourceBrowserURL is a web link to open, or "". Other kinds of address are
// only copied.
func resourceBrowserURL(r api.LauncherResource) string {
	if r.AccessURL == nil {
		return ""
	}
	u, err := url.Parse(*r.AccessURL)
	if err != nil {
		return ""
	}
	if scheme := strings.ToLower(u.Scheme); scheme != "http" && scheme != "https" {
		return ""
	}
	return u.String()
}

// maxCopyAddressLen bounds an address offered for "Copy Address".
const maxCopyAddressLen = 2048

// resourceCopyAddress is the address "Copy Address" puts on the clipboard, or
// "" when there's none to offer. The server chooses it and the user pastes it,
// often into a terminal, so it is offered only when it is one line of
// printable text: no control characters (a newline would run a pasted
// command), no invisible format characters such as bidi overrides that make
// it read differently, and at most maxCopyAddressLen bytes. It must also
// either look like a host or URL (copyAddressChar only: no whitespace and no
// shell syntax such as $, `, ;, | or quotes) or be exactly the address the
// row shows, so what is copied is what the user saw.
func resourceCopyAddress(r api.LauncherResource) string {
	v := r.AccessCopyValue
	if v == "" || len(v) > maxCopyAddressLen || !utf8.ValidString(v) {
		return ""
	}
	hostLike := true
	for _, c := range v {
		if unicode.IsControl(c) || unicode.Is(unicode.Cf, c) || c == '\u2028' || c == '\u2029' {
			return ""
		}
		hostLike = hostLike && copyAddressChar(c)
	}
	if !hostLike && v != resourceAddress(r) {
		return ""
	}
	return v
}

// copyAddressChar reports whether c may appear in a host or URL offered for
// "Copy Address" when the row shows something else: ASCII letters and digits
// and . - _ : / [ ] @ % ? = & # ~ +.
func copyAddressChar(c rune) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
		strings.ContainsRune(".-_:/[]@%?=&#~+", c)
}

// sshCommandName starts a copied SSH command: the Drivetek Connect CLI's ssh
// command (binary drivetek-connect), on Linux and Windows.
const sshCommandName = "drivetek-connect ssh"

// resourceSSHCommand is the command that opens an SSH session to the
// resource, as the web launcher shows it but with the Drivetek Connect CLI:
// `drivetek-connect ssh [user@]<alias or identifier>`. "" unless it's an SSH
// resource.
func resourceSSHCommand(r api.LauncherResource) string {
	if r.Mode != "ssh" {
		return ""
	}
	target := r.NiceID
	if r.Alias != nil {
		// An alias that isn't a plain name falls back to the identifier.
		if alias := strings.TrimSpace(*r.Alias); alias != "" && safeSSHTarget(alias) {
			target = alias
		}
	}
	// The command is pasted into a shell, and the server chooses the alias:
	// only offer it for a plain host-like name, never one with shell syntax,
	// whitespace or a leading "-" that ssh would read as an option.
	if !safeSSHTarget(target) {
		return ""
	}
	if r.PamMode != nil && *r.PamMode == "push" {
		return sshCommandName + " " + target
	}
	return fmt.Sprintf("%s user@%s", sshCommandName, target)
}

// safeSSHTarget reports whether target is letters, digits, '.', '_' and '-'
// only, not starting with '-'.
func safeSSHTarget(target string) bool {
	if target == "" || target[0] == '-' || len(target) > 253 {
		return false
	}
	for _, c := range target {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func resourceModeLabel(mode string) string {
	switch mode {
	case "host":
		return "Host"
	case "cidr":
		return "CIDR Range"
	case "http":
		return "HTTP"
	case "ssh":
		return "SSH"
	case "inference":
		return "AI Inference"
	case "gateway":
		return "Exit Node"
	case "":
		return "—"
	}
	return strings.ToUpper(mode[:1]) + mode[1:]
}
