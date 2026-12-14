package managers

import (
	"bufio"
	"io"
	"os"
	"strconv"
	"strings"
)

// subuidPath lists the subordinate UID ranges given to users for their user
// namespaces. Replaced in tests.
var subuidPath = "/etc/subuid"

// uidRange is count UIDs from first.
type uidRange struct {
	first, count uint64
}

// parseSubordinateRanges reads /etc/subuid lines, "owner:first:count", and
// returns their ranges. Blank lines, comments and malformed lines are
// skipped.
func parseSubordinateRanges(r io.Reader) []uidRange {
	var ranges []uidRange
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(line, ":")
		if len(fields) != 3 || fields[0] == "" {
			continue
		}
		first, err1 := strconv.ParseUint(fields[1], 10, 32)
		count, err2 := strconv.ParseUint(fields[2], 10, 32)
		if err1 != nil || err2 != nil || count == 0 {
			continue
		}
		ranges = append(ranges, uidRange{first: first, count: count})
	}
	return ranges
}

// subordinateRanges reads subuidPath; a missing or unreadable file has none.
func subordinateRanges() []uidRange {
	f, err := os.Open(subuidPath)
	if err != nil {
		return nil
	}
	defer f.Close()
	return parseSubordinateRanges(f)
}

// inSubordinateRange reports whether uid falls in one of ranges.
func inSubordinateRange(uid uint32, ranges []uidRange) bool {
	u := uint64(uid)
	for _, r := range ranges {
		if u >= r.first && u-r.first < r.count {
			return true
		}
	}
	return false
}
