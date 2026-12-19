package dns

import "strings"

// RoutingDomainsFromMatch turns the tunnel's DNS match-domain patterns
// (olm's MatchDomains, e.g. "*.internal") into the DNS suffixes a system
// resolver can route to the tunnel by itself (e.g. "internal").
//
// A pattern converts when it is "*.<suffix>" or a plain name, with no other
// wildcard. ok is false when the list is empty or any pattern can't be
// expressed as a suffix ("*", "host-0?.example", "a.*.example"): the caller
// must then keep capturing every query, as upstream olm does.
//
// Drivetek patch (see DRIVETEK-PATCH.md).
func RoutingDomainsFromMatch(patterns []string) (domains []string, ok bool) {
	seen := map[string]bool{}
	for _, p := range patterns {
		p = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(p)), ".")
		if p == "" {
			continue
		}
		p = strings.TrimPrefix(p, "*.")
		if p == "" || strings.ContainsAny(p, "*?") || strings.HasPrefix(p, ".") || strings.Contains(p, "..") {
			return nil, false
		}
		if !seen[p] {
			seen[p] = true
			domains = append(domains, p)
		}
	}
	if len(domains) == 0 {
		return nil, false
	}
	return domains, true
}
