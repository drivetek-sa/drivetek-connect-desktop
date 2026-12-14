package managers

import "github.com/t1nk333r/drivetek-connect-desktop/config"

// sessionAutoDownloadUpdates reports whether the user logged into session has
// automatic update downloads on. Their config is read as them
// (sessionUserConfig); if it can't be read, only the machine config counts.
func sessionAutoDownloadUpdates(session uint32) (bool, error) {
	data, err := sessionUserConfig(session)
	return config.AutoDownloadUpdatesEnabledWithUserConfig(data), err
}
