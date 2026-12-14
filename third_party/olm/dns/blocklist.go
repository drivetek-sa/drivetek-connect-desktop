package dns

import (
	"bufio"
	"fmt"
	"hash/maphash"
	"io"
	"slices"
	"strings"
)

const (
	// maxBlocklistLine bounds a single line when loading, so a malformed
	// payload can't make the scanner buffer grow without limit.
	maxBlocklistLine = 4096

	// MaxBlocklistEntries bounds the entries LoadBlocklist reads (Drivetek).
	// An inflate cap alone doesn't bound memory: a 4-byte line ("a.b\n")
	// costs an 8-byte hash, plus append's spare capacity. 4M entries (32 MiB
	// of hashes) is four times the largest real list (about a million
	// domains).
	MaxBlocklistEntries = 4 << 20
)

// ErrTooManyEntries is returned by LoadBlocklist for a list with more than
// MaxBlocklistEntries entries (Drivetek).
var ErrTooManyEntries = fmt.Errorf("blocklist has more than %d entries", MaxBlocklistEntries)

// Blocklist is an immutable set of blocked domain names. A name is blocked when
// it, or any parent domain of it, is in the set, so "example.com" also blocks
// "www.example.com".
//
// Entries are stored as sorted 64-bit hashes of the lowercase name rather
// than as strings. That costs 8 bytes per domain (about 4 MB for 500k
// domains), which matters in memory-constrained hosts such as the iOS network
// extension, and lookups need no allocation. A hash collision would block one
// unrelated name; with a 64-bit keyed hash and a list this size that is not a
// practical concern.
//
// Drivetek: the hash is keyed (hashSeed). Upstream used unkeyed FNV-1a, so
// whoever writes a list could craft an entry that collides with a domain of
// its choosing: blocking it while the list shows something else, sending it
// to the block page (with a certificate from the local CA), or lifting its
// block through the allow list.
type Blocklist struct {
	hashes []uint64
}

// NewBlocklist builds a Blocklist from domain names.
func NewBlocklist(domains []string) *Blocklist {
	hashes := make([]uint64, 0, len(domains))
	for _, d := range domains {
		if h, ok := hashEntry(d); ok {
			hashes = append(hashes, h)
		}
	}
	return finishBlocklist(hashes)
}

// LoadBlocklist reads newline separated domain names from r. Blank lines and
// lines starting with '#' are ignored.
func LoadBlocklist(r io.Reader) (*Blocklist, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, maxBlocklistLine), maxBlocklistLine)

	var hashes []uint64
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || line[0] == '#' {
			continue
		}
		if h, ok := hashEntry(line); ok {
			// Drivetek: stop at MaxBlocklistEntries rather than grow
			// without bound on a server-sent list.
			if len(hashes) >= MaxBlocklistEntries {
				return nil, ErrTooManyEntries
			}
			hashes = append(hashes, h)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return finishBlocklist(hashes), nil
}

func finishBlocklist(hashes []uint64) *Blocklist {
	slices.Sort(hashes)
	hashes = slices.Compact(hashes)
	// Drivetek: copy into a right-sized slice. slices.Clip kept the whole
	// backing array alive (append's spare capacity plus every duplicate
	// Compact removed); slices.Clone can round the capacity up too.
	exact := make([]uint64, len(hashes))
	copy(exact, hashes)
	return &Blocklist{hashes: exact}
}

// Len returns the number of distinct entries.
func (b *Blocklist) Len() int {
	if b == nil {
		return 0
	}
	return len(b.hashes)
}

// Blocked reports whether name, or one of its parent domains, is in the list.
// A trailing dot and letter case are ignored. A single-label parent such as a
// bare TLD is never checked, so one stray "com" entry cannot block everything.
func (b *Blocklist) Blocked(name string) bool {
	if b == nil || len(b.hashes) == 0 {
		return false
	}
	name = strings.TrimSuffix(name, ".")
	if name == "" || len(name) > 253 {
		return false
	}

	// Check the full name, then each suffix that starts after a dot, stopping
	// before the last label.
	for i := 0; i < len(name); i++ {
		if i != 0 && name[i-1] != '.' {
			continue
		}
		suffix := name[i:]
		if strings.IndexByte(suffix, '.') < 0 {
			return false
		}
		if _, found := slices.BinarySearch(b.hashes, hashLower(suffix)); found {
			return true
		}
	}
	return false
}

// hashEntry normalizes a list entry and hashes it. Entries without a dot
// (single labels, "localhost") are skipped.
func hashEntry(entry string) (uint64, bool) {
	entry = strings.TrimSuffix(strings.TrimSpace(entry), ".")
	if entry == "" || len(entry) > 253 || strings.IndexByte(entry, '.') < 0 {
		return 0, false
	}
	return hashLower(entry), true
}

// hashSeed keys hashLower with a random value per process (Drivetek), so
// collisions can't be computed ahead. Blocklists are rebuilt from their
// domain names in each process and never stored as hashes, so a new seed
// per run changes nothing else.
var hashSeed = maphash.MakeSeed()

// hashLower returns the keyed 64-bit hash (hash/maphash, seeded with
// hashSeed) of s with ASCII letters lowercased.
func hashLower(s string) uint64 {
	var h maphash.Hash
	h.SetSeed(hashSeed)
	var buf [64]byte
	for len(s) > 0 {
		n := copy(buf[:], s)
		for i := range n {
			if c := buf[i]; c >= 'A' && c <= 'Z' {
				buf[i] = c + 'a' - 'A'
			}
		}
		h.Write(buf[:n])
		s = s[n:]
	}
	return h.Sum64()
}
