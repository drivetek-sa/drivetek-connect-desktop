package managers

// On Windows Always-On stays as upstream has it: in memory, off until the UI
// sets it, and the manager service relaunches the UI while it is set. The
// saved, default-on keepalive is Linux only (keepalive_linux.go).

func alwaysOnDefault(key string) bool { return false }

func alwaysOnChanged(key string, enabled bool, source string) {}
