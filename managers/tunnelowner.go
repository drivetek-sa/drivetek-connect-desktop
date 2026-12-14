package managers

import (
	"encoding/json"
	"io"
	"os"
)

// tunnelOwnerIn returns the Owner field of the tunnel config at path, which
// only the manager writes (in a folder only root/SYSTEM and administrators
// can write), or "" when it can't be read.
func tunnelOwnerIn(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	var cfg struct {
		Owner string `json:"owner"`
	}
	if err := json.NewDecoder(io.LimitReader(f, 4<<20)).Decode(&cfg); err != nil {
		return ""
	}
	return cfg.Owner
}
