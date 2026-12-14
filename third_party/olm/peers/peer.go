package peers

import (
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/fosrl/newt/logger"
	"github.com/fosrl/newt/util"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"
)

// ConfigurePeer sets up or updates a peer within the WireGuard device.
// If siteConfig.ActiveLocalEndpoint is set, it takes priority over both the relay and the
// public endpoint since it's a directly-reachable address on the site host's local network.
func ConfigurePeer(dev *device.Device, siteConfig SiteConfig, privateKey wgtypes.Key, relay bool, persistentKeepalive int, publicDNS []string) error {
	return configurePeerResolved(dev, siteConfig, privateKey, relay, persistentKeepalive, publicDNS, "")
}

// configurePeerResolved is ConfigurePeer with the site's public or relay
// endpoint already resolved (Drivetek, see ResolveSiteEndpoint); an empty
// resolved resolves it here.
func configurePeerResolved(dev *device.Device, siteConfig SiteConfig, privateKey wgtypes.Key, relay bool, persistentKeepalive int, publicDNS []string, resolved string) error {
	var siteHost string
	if siteConfig.ActiveLocalEndpoint != "" {
		// Local endpoints are already literal ip:port pairs on the local network, no DNS resolution needed.
		siteHost = siteConfig.ActiveLocalEndpoint
	} else if resolved != "" {
		siteHost = resolved
	} else {
		var err error
		siteHost, err = ResolveSiteEndpoint(siteConfig, relay, publicDNS)
		if err != nil {
			return err
		}
	}

	// Collect all allowed IPs in a slice
	var allowedIPs []string
	allowedIPs = append(allowedIPs, serverAllowedIP(siteConfig.ServerIP))

	// Use AllowedIps if available, otherwise fall back to RemoteSubnets for backwards compatibility
	subnetsToAdd := siteConfig.AllowedIps

	// If we have anything to add, process them
	if len(subnetsToAdd) > 0 {
		// Add each subnet
		for _, subnet := range subnetsToAdd {
			subnet = strings.TrimSpace(subnet)
			if subnet != "" {
				allowedIPs = append(allowedIPs, subnet)
			}
		}
	}

	// Drivetek: FixKey returns an error instead of exiting (wgkey.go).
	publicKeyHex, err := FixKey(siteConfig.PublicKey)
	if err != nil {
		return fmt.Errorf("site %d: %w", siteConfig.SiteId, err)
	}

	// Drivetek: server values go into line-based config (wgkey.go).
	for _, allowedIP := range allowedIPs {
		if err := CheckAllowedIP(allowedIP); err != nil {
			return fmt.Errorf("site %d: %w", siteConfig.SiteId, err)
		}
	}
	if err := CheckUAPIValue(siteHost); err != nil {
		return fmt.Errorf("site %d endpoint: %w", siteConfig.SiteId, err)
	}
	// Drivetek: a bad port fails IpcSet only after the peer is half built.
	if err := CheckEndpoint(siteHost); err != nil {
		return fmt.Errorf("site %d endpoint: %w", siteConfig.SiteId, err)
	}

	// Construct WireGuard config for this peer
	var configBuilder strings.Builder
	configBuilder.WriteString(fmt.Sprintf("private_key=%s\n", keyHex(privateKey)))
	configBuilder.WriteString(fmt.Sprintf("public_key=%s\n", publicKeyHex))

	// Add each allowed IP separately
	for _, allowedIP := range allowedIPs {
		configBuilder.WriteString(fmt.Sprintf("allowed_ip=%s\n", allowedIP))
	}

	configBuilder.WriteString(fmt.Sprintf("endpoint=%s\n", siteHost))
	configBuilder.WriteString(fmt.Sprintf("persistent_keepalive_interval=%d\n", persistentKeepalive))

	config := configBuilder.String()
	// Drivetek: log the config without the private key.
	logger.Debug("Configuring peer %s (endpoint %s, allowed IPs %v)", siteConfig.PublicKey, siteHost, allowedIPs)

	if err := dev.IpcSet(config); err != nil {
		return fmt.Errorf("failed to configure WireGuard peer: %v", err)
	}

	return nil
}

// ResolveSiteEndpoint resolves the endpoint ConfigurePeer points a site at
// when it has no active local endpoint: its relay while relayed, otherwise
// its public endpoint, as a checked ip:port (Drivetek). AddPeer and
// UpdatePeer call it before claiming anything or removing the old peer, so
// a DNS failure or bad endpoint refuses the site with nothing to undo.
func ResolveSiteEndpoint(siteConfig SiteConfig, relay bool, publicDNS []string) (string, error) {
	var endpoint string
	if relay && siteConfig.RelayEndpoint != "" {
		endpoint = relayEndpoint(siteConfig)
	} else {
		endpoint = formatEndpoint(siteConfig.Endpoint)
	}
	siteHost, err := util.ResolveDomainUpstream(endpoint, publicDNS)
	if err != nil {
		return "", fmt.Errorf("failed to resolve endpoint for site %d: %v", siteConfig.SiteId, err)
	}
	if err := CheckUAPIValue(siteHost); err != nil {
		return "", fmt.Errorf("site %d endpoint: %w", siteConfig.SiteId, err)
	}
	if err := CheckEndpoint(siteHost); err != nil {
		return "", fmt.Errorf("site %d endpoint: %w", siteConfig.SiteId, err)
	}
	return siteHost, nil
}

// relayEndpoint is the relay host:port of a relayed site. Drivetek: with the
// port RelayPeer recorded (RelayPort); upstream rebuilt it with
// formatEndpoint, which appends the WireGuard port 51820, so a relayed site
// that was reconfigured (an update, a promotion) lost its relay.
func relayEndpoint(siteConfig SiteConfig) string {
	if siteConfig.RelayPort == 0 {
		return formatEndpoint(siteConfig.RelayEndpoint)
	}
	return net.JoinHostPort(relayHost(siteConfig.RelayEndpoint), strconv.Itoa(int(siteConfig.RelayPort)))
}

// carryRelay keeps the relay RelayPeer pointed old at in an update of the
// same site (Drivetek): RelayPort isn't on the wire, so an update has none
// and a relayed site fell back to formatEndpoint's port. The port is kept
// while the update names the same relay host or none (then the old relay
// host is kept too); a different host starts without one.
func carryRelay(update *SiteConfig, old SiteConfig) {
	if update.RelayPort != 0 || old.RelayPort == 0 {
		return
	}
	if update.RelayEndpoint == "" {
		update.RelayEndpoint = old.RelayEndpoint
	}
	if relayHost(update.RelayEndpoint) == relayHost(old.RelayEndpoint) {
		update.RelayPort = old.RelayPort
	}
}

// relayHost is a relay endpoint's host, without a port or brackets.
func relayHost(endpoint string) string {
	if h, _, err := net.SplitHostPort(endpoint); err == nil {
		endpoint = h
	}
	return strings.TrimSuffix(strings.TrimPrefix(endpoint, "["), "]")
}

// serverAllowedIP is the site's server IP as a /32 allowed IP.
func serverAllowedIP(serverIP string) string {
	// Split off the CIDR of the server IP which is just a string and add /32 for the allowed IP
	allowedIp := strings.Split(serverIP, "/")
	if len(allowedIp) > 1 {
		allowedIp[1] = "32"
	} else {
		allowedIp = append(allowedIp, "32")
	}
	return strings.Join(allowedIp, "/")
}

// RemovePeer removes a peer from the WireGuard device
func RemovePeer(dev *device.Device, siteId int, publicKey string) error {
	// Construct WireGuard config to remove the peer
	var configBuilder strings.Builder
	publicKeyHex, err := FixKey(publicKey) // Drivetek: an error, not os.Exit
	if err != nil {
		return err
	}
	configBuilder.WriteString(fmt.Sprintf("public_key=%s\n", publicKeyHex))
	configBuilder.WriteString("remove=true\n")

	config := configBuilder.String()
	logger.Debug("Removing peer with config: %s", config)

	err = dev.IpcSet(config)
	if err != nil {
		return fmt.Errorf("failed to remove WireGuard peer: %v", err)
	}

	return nil
}

// AddAllowedIP adds a single allowed IP to an existing peer without reconfiguring the entire peer
func AddAllowedIP(dev *device.Device, publicKey string, allowedIP string) error {
	var configBuilder strings.Builder
	publicKeyHex, err := FixKey(publicKey) // Drivetek: an error, not os.Exit
	if err != nil {
		return err
	}
	if err := CheckAllowedIP(allowedIP); err != nil { // Drivetek
		return err
	}
	configBuilder.WriteString(fmt.Sprintf("public_key=%s\n", publicKeyHex))
	configBuilder.WriteString("update_only=true\n")
	configBuilder.WriteString(fmt.Sprintf("allowed_ip=%s\n", allowedIP))

	config := configBuilder.String()
	logger.Debug("Adding allowed IP to peer with config: %s", config)

	err = dev.IpcSet(config)
	if err != nil {
		return fmt.Errorf("failed to add allowed IP to WireGuard peer: %v", err)
	}

	return nil
}

// RemoveAllowedIP removes a single allowed IP from an existing peer by replacing the allowed IPs list
// This requires providing all the allowed IPs that should remain after removal
func RemoveAllowedIP(dev *device.Device, publicKey string, remainingAllowedIPs []string) error {
	var configBuilder strings.Builder
	publicKeyHex, err := FixKey(publicKey) // Drivetek: an error, not os.Exit
	if err != nil {
		return err
	}
	configBuilder.WriteString(fmt.Sprintf("public_key=%s\n", publicKeyHex))
	configBuilder.WriteString("update_only=true\n")
	configBuilder.WriteString("replace_allowed_ips=true\n")

	// Add each remaining allowed IP
	for _, allowedIP := range remainingAllowedIPs {
		if err := CheckAllowedIP(allowedIP); err != nil { // Drivetek
			return err
		}
		configBuilder.WriteString(fmt.Sprintf("allowed_ip=%s\n", allowedIP))
	}

	config := configBuilder.String()
	logger.Debug("Removing allowed IP from peer with config: %s", config)

	err = dev.IpcSet(config)
	if err != nil {
		return fmt.Errorf("failed to remove allowed IP from WireGuard peer: %v", err)
	}

	return nil
}

// UpdatePersistentKeepalive updates the persistent keepalive interval for a peer without recreating it
func UpdatePersistentKeepalive(dev *device.Device, publicKey string, interval int) error {
	var configBuilder strings.Builder
	publicKeyHex, err := FixKey(publicKey) // Drivetek: an error, not os.Exit
	if err != nil {
		return err
	}
	configBuilder.WriteString(fmt.Sprintf("public_key=%s\n", publicKeyHex))
	configBuilder.WriteString("update_only=true\n")
	configBuilder.WriteString(fmt.Sprintf("persistent_keepalive_interval=%d\n", interval))

	config := configBuilder.String()
	logger.Debug("Updating persistent keepalive for peer with config: %s", config)

	err = dev.IpcSet(config)
	if err != nil {
		return fmt.Errorf("failed to update persistent keepalive for WireGuard peer: %v", err)
	}

	return nil
}

func formatEndpoint(endpoint string) string {
	if strings.Contains(endpoint, ":") {
		return endpoint
	}
	return endpoint + ":51820"
}
