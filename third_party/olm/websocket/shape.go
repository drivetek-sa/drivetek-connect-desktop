package websocket

// Drivetek: a shape check on a message's data before any handler decodes it.
//
// The byte caps (maxMessageSize, maxDataSize) did not bound memory, because
// decoding multiplies small JSON values into large Go values: each 3-byte
// `{}` in `{"sites":[{},{},…]}` becomes a 216-byte peers.SiteConfig, so a
// 32 MiB olm/wg/connect decoded to about 8 GiB, and a batched olm/wg/peer/add
// under 4 MiB to about 1 GiB. Capping array lengths and the number of values
// bounds what any handler's json.Unmarshal can build.

import (
	"errors"
	"fmt"
)

const (
	// maxJSONArrayLen bounds one array. The largest real arrays are a
	// connect or sync message's sites (one WireGuard peer each) and an
	// org's exit nodes; 20,000 peers is far past what one client tunnel
	// runs, and 20,000 SiteConfigs decode to about 4 MiB.
	maxJSONArrayLen = 20_000
	// maxJSONValues bounds the values in one message (every object, array,
	// string, number, bool and null, keys not counted). A big org of 5,000
	// sites with three local endpoints, four subnets and ten aliases each
	// comes to about 250,000; the cap is twice that. With every array of
	// sites capped above, the rest are at most 32-byte Alias values or
	// 16-byte strings, so a message decodes to some 20 MiB beyond its own
	// bytes at worst.
	maxJSONValues = 500_000
	// maxJSONDepth bounds nesting. Real messages nest four deep (data,
	// sites, a site, its aliases, an alias).
	maxJSONDepth = 32
)

var errJSONShape = errors.New("message data too large to decode")

// checkJSONShape reports an error if data has an array longer than
// maxJSONArrayLen, more than maxJSONValues values, or nesting deeper than
// maxJSONDepth. It scans the bytes without allocating, so a message that
// fails costs nothing beyond what was read. data must be valid JSON, as a
// json.RawMessage filled by json.Unmarshal is; malformed input is reported
// as an error, not checked further.
func checkJSONShape(data []byte) error {
	type level struct {
		array   bool
		members int
	}
	var stack [maxJSONDepth]level
	depth := 0
	values := 0

	// member counts a new value starting at the current level: an array
	// element, an object member's value (its key isn't counted), or the
	// top-level value.
	member := func() error {
		values++
		if values > maxJSONValues {
			return fmt.Errorf("%w: over %d values", errJSONShape, maxJSONValues)
		}
		if depth > 0 {
			l := &stack[depth-1]
			l.members++
			if l.array && l.members > maxJSONArrayLen {
				return fmt.Errorf("%w: an array has over %d elements", errJSONShape, maxJSONArrayLen)
			}
		}
		return nil
	}
	// pending is set after '[' or ',' in an array, and after ':' in an
	// object: the next non-space byte starts a value. In an object, a
	// string after '{' or ',' is a key, so pending stays false there.
	pending := true

	for i := 0; i < len(data); i++ {
		c := data[i]
		switch c {
		case ' ', '\t', '\n', '\r':
			continue
		}
		if pending {
			pending = false
			// ']' right after '[' closes an empty array; anything else
			// starts a value.
			if c != ']' {
				if err := member(); err != nil {
					return err
				}
			}
		}
		switch c {
		case '"':
			// Skip the string, keys included.
			for i++; i < len(data) && data[i] != '"'; i++ {
				if data[i] == '\\' {
					i++
				}
			}
			if i >= len(data) {
				return fmt.Errorf("%w: unterminated string", errJSONShape)
			}
		case '[', '{':
			if depth == maxJSONDepth {
				return fmt.Errorf("%w: nested over %d deep", errJSONShape, maxJSONDepth)
			}
			stack[depth] = level{array: c == '['}
			depth++
			pending = c == '['
		case ']', '}':
			if depth == 0 || stack[depth-1].array != (c == ']') {
				return fmt.Errorf("%w: unbalanced", errJSONShape)
			}
			depth--
		case ',':
			if depth == 0 {
				return fmt.Errorf("%w: stray comma", errJSONShape)
			}
			pending = stack[depth-1].array
		case ':':
			pending = true
		}
	}
	if depth != 0 {
		return fmt.Errorf("%w: unbalanced", errJSONShape)
	}
	return nil
}
