package olm

// Drivetek: a cap on the remote subnets and aliases one server message may
// carry. The websocket shape limits allow about 480,000 strings in a
// connect or sync, and each subnet became a route through newt's
// AddIPv4IncludedRoute, which scans every route already added for a
// duplicate: hours of work for the root/SYSTEM process on the read
// goroutine. 50,000 is ten times a 5,000-site org with ten aliases a site.

import (
	"fmt"

	"github.com/fosrl/newt/logger"
	"github.com/fosrl/olm/peers"
)

const maxSiteEntriesPerMessage = 50_000

// siteEntries counts the remote subnets and aliases of sites.
func siteEntries(sites []peers.SiteConfig) int {
	n := 0
	for _, s := range sites {
		n += len(s.RemoteSubnets) + len(s.Aliases)
	}
	return n
}

// checkSiteEntries logs and returns an error when a message of
// messageType carries more than maxSiteEntriesPerMessage subnets and
// aliases (n), so its handler drops it.
func checkSiteEntries(messageType string, n int) error {
	if n <= maxSiteEntriesPerMessage {
		return nil
	}
	err := fmt.Errorf("%d remote subnets and aliases, over the %d limit", n, maxSiteEntriesPerMessage)
	logger.Error("Dropping %s message: %v", messageType, err)
	return err
}

// rejectFullSet drops a connect or sync over the cap and puts the reason in
// the status, as the websocket limits do (see OnMessageRejected).
func (o *Olm) rejectFullSet(messageType string, err error) {
	code, message := rejectedMessageError(messageType, err.Error())
	o.apiServer.SetOlmError(code, message)
	if o.olmConfig.OnOlmError != nil {
		go o.olmConfig.OnOlmError(code, message)
	}
}
