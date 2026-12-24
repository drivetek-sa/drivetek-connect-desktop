package tunnel

import (
	"github.com/fosrl/newt/logger"
)

// destroyTunnel performs cleanup and tears down the tunnel
func (s *tunnelService) destroyTunnel(config Config) {
	logger.Debug("Destroy tunnel called")

	o := s.olm
	o.StopApi()
	if !runWithin(stopTunnelTimeout, func() { _ = o.StopTunnel() }) {
		logger.Error("olm did not stop within %v; the stacks of all goroutines follow", stopTunnelTimeout)
		logGoroutineStacks()
	}

	s.olm = nil

	logger.Debug("Destroy tunnel completed successfully")
}
