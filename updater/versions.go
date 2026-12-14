package updater

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/fosrl/newt/logger"
	"github.com/t1nk333r/drivetek-connect-desktop/version"
)

// parseVersion splits a dotted version such as 1.2.3 into its numbers.
func parseVersion(v string) ([]uint64, error) {
	parts := strings.Split(v, ".")
	nums := make([]uint64, len(parts))
	for i, p := range parts {
		if len(p) == 0 {
			return nil, errors.New("Empty version part")
		}
		n, err := strconv.ParseUint(p, 10, 16)
		if err != nil {
			return nil, errors.New("Invalid version integer part")
		}
		nums[i] = n
	}
	return nums, nil
}

// compareVersions returns -1, 0 or 1 as a is older than, the same as or
// newer than b. Missing parts count as 0, so 1.2 equals 1.2.0.
func compareVersions(a, b string) (int, error) {
	aParts, err := parseVersion(a)
	if err != nil {
		return 0, err
	}
	bParts, err := parseVersion(b)
	if err != nil {
		return 0, err
	}
	l := len(aParts)
	if len(bParts) > l {
		l = len(bParts)
	}
	for i := 0; i < l; i++ {
		var aP, bP uint64
		if i < len(aParts) {
			aP = aParts[i]
		}
		if i < len(bParts) {
			bP = bParts[i]
		}
		if aP != bP {
			if aP > bP {
				return 1, nil
			}
			return -1, nil
		}
	}
	return 0, nil
}

func versionNewerThanUs(candidate string) (bool, error) {
	c, err := compareVersions(candidate, version.Number)
	if err != nil {
		return false, err
	}
	logger.Debug("Updater: Comparing versions - candidate: %s, current: %s, candidate is newer: %v", candidate, version.Number, c > 0)
	return c > 0, nil
}

// findCandidate returns the newest update in candidates for this machine
// that is newer than the running version, or nil if there is none. The
// manifest is a map, so the files are checked in sorted order and the
// highest version wins, whatever order the map gives.
func findCandidate(candidates fileList) (*UpdateFound, error) {
	prefix, suffix := candidatePattern()
	logger.Debug("Updater: findCandidate() - Current version: %s, Architecture: %s", version.Number, version.Arch())
	logger.Debug("Updater: Looking for files matching prefix: %s, suffix: %s", prefix, suffix)
	logger.Debug("Updater: Total files in manifest: %d", len(candidates))

	names := make([]string, 0, len(candidates))
	for name := range candidates {
		names = append(names, name)
	}
	sort.Strings(names)

	var best *UpdateFound
	for _, name := range names {
		if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, suffix) {
			logger.Debug("Updater: File %s does not match pattern", name)
			continue
		}
		candidateVersion := strings.TrimSuffix(strings.TrimPrefix(name, prefix), suffix)
		if len(candidateVersion) > 128 {
			return nil, errors.New("Version length is too long")
		}
		newer, err := versionNewerThanUs(candidateVersion)
		if err != nil {
			return nil, fmt.Errorf("error comparing version %s: %w", candidateVersion, err)
		}
		if !newer {
			continue
		}
		if best != nil {
			// Both versions parsed above, so this can't fail.
			if c, _ := compareVersions(candidateVersion, best.version); c <= 0 {
				continue
			}
		}
		entry := candidates[name]
		best = &UpdateFound{
			name:             name,
			version:          candidateVersion,
			hash:             entry.hash,
			downloadLocation: entry.downloadLocation,
		}
	}
	if best == nil {
		logger.Debug("Updater: No update candidate found after checking all %d files", len(candidates))
	} else {
		logger.Debug("Updater: Update candidate found: %s (hash: %x, location: %s)", best.name, best.hash, best.downloadLocation)
	}
	return best, nil
}
