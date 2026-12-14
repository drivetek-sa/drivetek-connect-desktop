//go:build windows

package config

// ReadUserConfigIn reads the per-user config file under localAppData, a
// user's LOCALAPPDATA folder, or returns nil and no error when there is none.
// It refuses a localAppData that is not a plain local path
// (CheckLocalDrivePath). The manager service calls it while impersonating the
// user, so the file is opened with the user's access, never SYSTEM's, and a
// link at the file is refused (readConfigBytes doesn't follow links on
// Windows; only the user's own UI does, see ConfigManager.loadUserConfig).
func ReadUserConfigIn(localAppData string) ([]byte, error) {
	if err := CheckLocalDrivePath(localAppData); err != nil {
		return nil, err
	}
	return readConfigBytes(configFileIn(userDataDirIn(localAppData)))
}
