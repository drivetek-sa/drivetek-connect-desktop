package fingerprint

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fosrl/newt/logger"
	"github.com/t1nk333r/drivetek-connect-desktop/config"
	"golang.org/x/sys/unix"
)

// PostureChecks are the device posture checks reported on Linux. The field
// names match fosrl/cli's Linux client, which the server already accepts.
type PostureChecks struct {
	// Platform-agnostic checks

	DiskEncrypted   bool `json:"diskEncrypted"`
	FirewallEnabled bool `json:"firewallEnabled"`
	TpmAvailable    bool `json:"tpmAvailable"`

	// Linux-specific posture check information

	LinuxAppArmorEnabled bool `json:"linuxAppArmorEnabled"`
	LinuxSELinuxEnabled  bool `json:"linuxSELinuxEnabled"`
}

const (
	dmiDir         = "/sys/class/dmi/id"
	commandTimeout = 10 * time.Second
)

// gatherDevicePosture collects the fingerprint and posture checks. The daemon
// runs it as root, which the serial number and firewall checks need.
func gatherDevicePosture() (*Fingerprint, *PostureChecks) {
	logger.Debug("Fingerprint: gatherDevicePosture() starting")

	fp := &Fingerprint{
		Platform:     "linux",
		Architecture: runtime.GOARCH,
		OSVersion:    osVersion(),
		DeviceModel:  readTrimmed(filepath.Join(dmiDir, "product_name")),
	}
	if u, err := user.Current(); err == nil {
		fp.Username = u.Username
	}
	fp.Hostname, _ = os.Hostname()
	var uts unix.Utsname
	if unix.Uname(&uts) == nil {
		fp.KernelVersion = unix.ByteSliceToString(uts.Release[:])
	}

	postures := &PostureChecks{}
	var wg sync.WaitGroup
	wg.Go(func() { postures.DiskEncrypted = rootFilesystemEncrypted() })
	wg.Go(func() { postures.FirewallEnabled = firewallEnabled() })
	wg.Go(func() {
		postures.TpmAvailable = fileExists("/dev/tpmrm0") || fileExists("/dev/tpm0")
		postures.LinuxAppArmorEnabled = strings.HasPrefix(
			strings.ToUpper(readTrimmed("/sys/module/apparmor/parameters/enabled")), "Y")
		// The kernel reports enforcing mode here without needing getenforce.
		postures.LinuxSELinuxEnabled = readTrimmed("/sys/fs/selinux/enforce") == "1"
	})
	wg.Wait()

	fp.SerialNumber = resolveSerialNumber()
	fp.PlatformFingerprint = computePlatformFingerprint(fp.SerialNumber)

	logger.Debug("Fingerprint: gatherDevicePosture() finished (hostname=%q, model=%q, hasSerial=%v)",
		fp.Hostname, fp.DeviceModel, fp.SerialNumber != "")
	return fp, postures
}

// resolveSerialNumber reads the DMI serial (root-only) and falls back to the
// last good value, so a failed read doesn't change the platform fingerprint.
func resolveSerialNumber() string {
	serial := readTrimmed(filepath.Join(dmiDir, "product_serial"))
	if isUsefulSerial(serial) {
		saveCachedSerial(serial)
		return serial
	}
	if cached := loadCachedSerial(); cached != "" {
		logger.Debug("Fingerprint: DMI serial unavailable, falling back to cached serial")
		return cached
	}
	return ""
}

// serialCachePath is in the daemon's state directory when running as root,
// otherwise in the user's data directory.
func serialCachePath() string {
	if os.Geteuid() == 0 {
		return filepath.Join(config.GetProgramDataDir(), serialCacheFileName)
	}
	return filepath.Join(config.UserDataDir(), serialCacheFileName)
}

// cpuFingerprint takes stable fields of the first CPU in /proc/cpuinfo, in the
// same form as fosrl/cli's Linux client.
func cpuFingerprint() string {
	f, err := os.Open("/proc/cpuinfo")
	if err != nil {
		return ""
	}
	defer f.Close()

	allowed := map[string]string{
		"vendor_id":       "vendor",
		"model name":      "model_name",
		"cpu family":      "family",
		"model":           "model",
		"stepping":        "stepping",
		"cpu cores":       "cores",
		"siblings":        "siblings",
		"cpu implementer": "implementer",
		"cpu part":        "part",
		"cpu revision":    "revision",
	}
	values := make(map[string]string)
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		key, val, ok := strings.Cut(scanner.Text(), ":")
		if !ok {
			continue
		}
		if name, ok := allowed[strings.ToLower(strings.TrimSpace(key))]; ok {
			if _, seen := values[name]; !seen {
				if v := normalize(val); v != "" {
					values[name] = v
				}
			}
		}
	}

	var out []string
	for _, k := range []string{"vendor", "model_name", "family", "model", "stepping", "cores", "siblings", "implementer", "part", "revision"} {
		if v, ok := values[k]; ok {
			out = append(out, k+"="+v)
		}
	}
	return strings.Join(out, "|")
}

// dmiFingerprint reads the same DMI fields the Windows client reads from the
// registry, under the same keys.
func dmiFingerprint() string {
	var parts []string
	for _, f := range []struct{ file, key string }{
		{"sys_vendor", "sys_vendor"},
		{"product_name", "product_name"},
		{"product_sku", "sku"},
		{"board_vendor", "board_vendor"},
		{"board_name", "board_name"},
	} {
		if v := readTrimmed(filepath.Join(dmiDir, f.file)); v != "" {
			parts = append(parts, f.key+"="+normalize(v))
		}
	}
	return strings.Join(parts, "|")
}

// osVersion returns e.g. "Ubuntu 24.04.1 LTS (Noble Numbat)" or "Arch Linux".
func osVersion() string {
	release := parseOSRelease()
	if release["NAME"] != "" && release["VERSION"] != "" {
		return release["NAME"] + " " + release["VERSION"]
	}
	if release["PRETTY_NAME"] != "" {
		return release["PRETTY_NAME"]
	}
	return release["NAME"]
}

func parseOSRelease() map[string]string {
	values := make(map[string]string)
	f, err := os.Open("/etc/os-release")
	if err != nil {
		if f, err = os.Open("/usr/lib/os-release"); err != nil {
			return values
		}
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if key, val, ok := strings.Cut(line, "="); ok {
			values[key] = strings.Trim(val, `"'`)
		}
	}
	return values
}

// rootFilesystemEncrypted reports whether / sits on a dm-crypt (LUKS) device,
// following device-mapper and LVM layers down through /sys/class/block.
func rootFilesystemEncrypted() bool {
	var st unix.Stat_t
	if err := unix.Stat("/", &st); err != nil {
		return false
	}
	dev := blockDeviceName(unix.Major(st.Dev), unix.Minor(st.Dev))
	if dev == "" {
		// Btrfs and other filesystems report a virtual device; fall back to
		// the source in the mount table.
		dev = rootMountSourceDevice()
	}
	return dev != "" && blockDeviceEncrypted(dev, 0)
}

func blockDeviceName(major, minor uint32) string {
	link, err := os.Readlink("/sys/dev/block/" + strconv.FormatUint(uint64(major), 10) + ":" + strconv.FormatUint(uint64(minor), 10))
	if err != nil {
		return ""
	}
	return filepath.Base(link)
}

func rootMountSourceDevice() string {
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return ""
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		// Fields: id parent major:minor root mountpoint ... - fstype source options
		pre, post, ok := strings.Cut(scanner.Text(), " - ")
		fields := strings.Fields(pre)
		if !ok || len(fields) < 5 || fields[4] != "/" {
			continue
		}
		after := strings.Fields(post)
		if len(after) < 2 {
			return ""
		}
		resolved, err := filepath.EvalSymlinks(after[1])
		if err != nil || !strings.HasPrefix(resolved, "/dev/") {
			return ""
		}
		return filepath.Base(resolved)
	}
	return ""
}

func blockDeviceEncrypted(dev string, depth int) bool {
	if depth > 8 {
		return false
	}
	base := filepath.Join("/sys/class/block", dev)
	if strings.HasPrefix(readTrimmed(filepath.Join(base, "dm", "uuid")), "CRYPT-") {
		return true
	}
	// A partition's holder chain starts at its parent disk's entry, but its
	// slaves are listed on the partition itself.
	slaves, _ := os.ReadDir(filepath.Join(base, "slaves"))
	for _, s := range slaves {
		if blockDeviceEncrypted(s.Name(), depth+1) {
			return true
		}
	}
	return false
}

// firewallEnabled reports an active ufw or firewalld, or nftables or
// iptables rules that filter incoming traffic (an input chain that drops or
// rejects some of it). Any rules at all, as fosrl/cli's Linux client counts
// them, don't do: the tunnel's own olm_* tables, NetworkManager's
// connection sharing (nm-shared-*) and container NAT rules would read as a
// firewall on a computer that has none.
func firewallEnabled() bool {
	if out, ok := runCommand("ufw", "status"); ok && strings.Contains(strings.ToLower(out), "status: active") {
		return true
	}
	if out, ok := runCommand("firewall-cmd", "--state"); ok && strings.TrimSpace(out) == "running" {
		return true
	}
	if out, ok := runCommand("nft", "-j", "list", "ruleset"); ok && nftInputFiltered(out) {
		return true
	}
	if out, ok := runCommand("iptables", "-S"); ok && iptablesInputFiltered(out) {
		return true
	}
	return false
}

// nftRulesetItem is one entry of `nft -j list ruleset`: a table, chain or
// rule (other kinds are ignored).
type nftRulesetItem struct {
	Table *struct {
		Family string `json:"family"`
		Name   string `json:"name"`
	} `json:"table"`
	Chain *struct {
		Family string `json:"family"`
		Table  string `json:"table"`
		Name   string `json:"name"`
		Type   string `json:"type"`
		Hook   string `json:"hook"`
		Policy string `json:"policy"`
	} `json:"chain"`
	Rule *struct {
		Family string            `json:"family"`
		Table  string            `json:"table"`
		Chain  string            `json:"chain"`
		Expr   []json.RawMessage `json:"expr"`
	} `json:"rule"`
	Map *struct {
		Family string          `json:"family"`
		Table  string          `json:"table"`
		Name   string          `json:"name"`
		Map    string          `json:"map"`
		Elem   json.RawMessage `json:"elem"`
	} `json:"map"`
}

// nftVerdicts calls drop for each drop or reject verdict in raw, a verdict
// map's data (`vmap`) or elements, and jump with each chain a jump or goto
// verdict in it names.
func nftVerdicts(raw json.RawMessage, drop func(), jump func(string)) {
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) == nil {
		for k, v := range obj {
			switch k {
			case "drop", "reject":
				drop()
			case "jump", "goto":
				var target struct {
					Target string `json:"target"`
				}
				if json.Unmarshal(v, &target) == nil && target.Target != "" {
					jump(target.Target)
					continue
				}
			}
			nftVerdicts(v, drop, jump)
		}
		return
	}
	var arr []json.RawMessage
	if json.Unmarshal(raw, &arr) == nil {
		for _, v := range arr {
			nftVerdicts(v, drop, jump)
		}
	}
}

// nftIgnoredTable reports whether a table is one whose rules aren't the
// computer's firewall: the tunnel's own (olm_*) and NetworkManager's
// connection sharing (nm-shared-*).
func nftIgnoredTable(name string) bool {
	return strings.HasPrefix(name, "olm_") || strings.HasPrefix(name, "olm-") || strings.HasPrefix(name, "nm-shared-")
}

// nftInputFiltered reports whether `nft -j list ruleset` output has an
// ip, ip6 or inet filter chain on the input hook that drops traffic: its
// policy is drop, or it (or a chain it jumps to in the same table) has a
// drop or reject rule, or a verdict map (`vmap`, inline or named) with a
// drop or reject verdict, such as `ct state vmap { invalid : drop, ... }`.
func nftInputFiltered(out string) bool {
	var ruleset struct {
		Nftables []nftRulesetItem `json:"nftables"`
	}
	if err := json.Unmarshal([]byte(out), &ruleset); err != nil {
		return false
	}
	type chainKey struct{ family, table, name string }
	var inputChains []chainKey
	drops := map[chainKey]bool{}
	jumps := map[chainKey][]string{}
	// Named verdict maps: whether one has a drop and the chains it jumps
	// to, and the rules that use one (`vmap @name`), resolved below.
	type mapKey struct{ family, table, name string }
	mapDrops := map[mapKey]bool{}
	mapJumps := map[mapKey][]string{}
	mapUsers := map[mapKey][]chainKey{}
	for _, item := range ruleset.Nftables {
		switch {
		case item.Map != nil:
			m := item.Map
			if m.Map != "verdict" || nftIgnoredTable(m.Table) {
				continue
			}
			key := mapKey{m.Family, m.Table, m.Name}
			nftVerdicts(m.Elem, func() { mapDrops[key] = true }, func(target string) {
				mapJumps[key] = append(mapJumps[key], target)
			})
		case item.Chain != nil:
			c := item.Chain
			if nftIgnoredTable(c.Table) {
				continue
			}
			switch c.Family {
			case "ip", "ip6", "inet":
			default:
				continue
			}
			key := chainKey{c.Family, c.Table, c.Name}
			if c.Type == "filter" && c.Hook == "input" {
				inputChains = append(inputChains, key)
				if c.Policy == "drop" {
					drops[key] = true
				}
			}
		case item.Rule != nil:
			r := item.Rule
			if nftIgnoredTable(r.Table) {
				continue
			}
			key := chainKey{r.Family, r.Table, r.Chain}
			for _, raw := range r.Expr {
				var expr map[string]json.RawMessage
				if json.Unmarshal(raw, &expr) != nil {
					continue
				}
				if _, ok := expr["drop"]; ok {
					drops[key] = true
				}
				if _, ok := expr["reject"]; ok {
					drops[key] = true
				}
				for _, verb := range []string{"jump", "goto"} {
					var target struct {
						Target string `json:"target"`
					}
					if v, ok := expr[verb]; ok && json.Unmarshal(v, &target) == nil && target.Target != "" {
						jumps[key] = append(jumps[key], target.Target)
					}
				}
				if v, ok := expr["vmap"]; ok {
					var vmap struct {
						Data json.RawMessage `json:"data"`
					}
					if json.Unmarshal(v, &vmap) != nil {
						continue
					}
					var named string
					if json.Unmarshal(vmap.Data, &named) == nil {
						if name, ok := strings.CutPrefix(named, "@"); ok {
							mk := mapKey{r.Family, r.Table, name}
							mapUsers[mk] = append(mapUsers[mk], key)
						}
						continue
					}
					nftVerdicts(vmap.Data, func() { drops[key] = true }, func(target string) {
						jumps[key] = append(jumps[key], target)
					})
				}
			}
		}
	}
	for mk, users := range mapUsers {
		for _, key := range users {
			if mapDrops[mk] {
				drops[key] = true
			}
			jumps[key] = append(jumps[key], mapJumps[mk]...)
		}
	}
	for _, start := range inputChains {
		seen := map[chainKey]bool{}
		queue := []chainKey{start}
		for len(queue) > 0 && len(seen) < 256 {
			key := queue[0]
			queue = queue[1:]
			if seen[key] {
				continue
			}
			seen[key] = true
			if drops[key] {
				return true
			}
			for _, target := range jumps[key] {
				queue = append(queue, chainKey{key.family, key.table, target})
			}
		}
	}
	return false
}

// iptablesInputFiltered reports whether `iptables -S` output (the filter
// table) shows the INPUT chain dropping traffic: a DROP policy, a DROP or
// REJECT rule, or a rule jumping to a user chain that has one (followed
// one level; ufw, firewalld and Docker all keep their drops in chains
// INPUT jumps to). For iptables-nft this repeats the nftables check; it
// matters with iptables-legacy, whose rules nft doesn't list.
func iptablesInputFiltered(out string) bool {
	drops := map[string]bool{}
	var inputTargets []string
	for line := range strings.SplitSeq(out, "\n") {
		fields := strings.Fields(line)
		switch {
		case len(fields) >= 3 && fields[0] == "-P" && fields[1] == "INPUT" && fields[2] == "DROP":
			return true
		case len(fields) >= 2 && fields[0] == "-A":
			for i := 2; i+1 < len(fields); i++ {
				if fields[i] != "-j" && fields[i] != "-g" {
					continue
				}
				target := fields[i+1]
				switch {
				case target == "DROP" || target == "REJECT":
					drops[fields[1]] = true
				case fields[1] == "INPUT":
					inputTargets = append(inputTargets, target)
				}
			}
		}
	}
	if drops["INPUT"] {
		return true
	}
	for _, target := range inputTargets {
		if drops[target] {
			return true
		}
	}
	return false
}

func runCommand(name string, args ...string) (string, bool) {
	path, err := exec.LookPath(name)
	if err != nil {
		return "", false
	}
	ctx, cancel := context.WithTimeout(context.Background(), commandTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, args...).Output()
	if err != nil {
		return "", false
	}
	return string(out), true
}

func readTrimmed(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
