//go:build linux && !android

package blockpage

// Drivetek: tests for the browser policy folder checks (policydir_linux.go)
// and the symlink-safe writeFileAtomic.

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// useTestPolicyRoot makes checkPolicyDir walk from root and expect this
// user as the owner, so the checks run without root.
func useTestPolicyRoot(t *testing.T, root string) {
	t.Helper()
	oldRoot, oldUID := policyRoot, policyUID
	policyRoot, policyUID = root, os.Getuid()
	t.Cleanup(func() { policyRoot, policyUID = oldRoot, oldUID })
}

func TestCheckPolicyDir(t *testing.T) {
	root := t.TempDir()
	uid := os.Getuid()

	// Missing folders are created 0755 and pass.
	dir := filepath.Join(root, "etc/opt/chrome/policies/managed")
	if err := checkPolicyDir(root, uid, dir, true); err != nil {
		t.Fatalf("new folder: %v", err)
	}
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o755 {
		t.Fatalf("folder not created 0755: %v %v", fi, err)
	}
	if err := checkPolicyDir(root, uid, dir, false); err != nil {
		t.Errorf("existing folder: %v", err)
	}

	// Without create, a missing folder ends the walk and is not created.
	missing := filepath.Join(root, "usr/lib/firefox/distribution")
	if err := checkPolicyDir(root, uid, missing, false); err != nil {
		t.Errorf("missing folder: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(root, "usr")); !os.IsNotExist(err) {
		t.Error("a folder was created without create")
	}

	// Another owner.
	if err := checkPolicyDir(root, uid+1, dir, false); !isUntrusted(err) {
		t.Errorf("folder of another user: got %v, want untrusted", err)
	}

	// Outside root.
	if err := checkPolicyDir(root, uid, filepath.Dir(root), false); !isUntrusted(err) {
		t.Errorf("folder outside root: got %v, want untrusted", err)
	}

	// A symlinked folder on the way, as a user owning /opt/firefox could
	// make distribution point at another browser's policy folder.
	install := filepath.Join(root, "opt/firefox")
	mustMkdir(t, install)
	if err := os.Symlink(dir, filepath.Join(install, "distribution")); err != nil {
		t.Fatal(err)
	}
	for _, create := range []bool{false, true} {
		if err := checkPolicyDir(root, uid, filepath.Join(install, "distribution"), create); !isUntrusted(err) {
			t.Errorf("symlinked folder (create %v): got %v, want untrusted", create, err)
		}
	}

	// A folder above the target that others can write to.
	if err := os.Chmod(filepath.Join(root, "etc/opt"), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := checkPolicyDir(root, uid, dir, false); !isUntrusted(err) {
		t.Errorf("group/other-writable parent: got %v, want untrusted", err)
	}
	if err := os.Chmod(filepath.Join(root, "etc/opt"), 0o775); err != nil {
		t.Fatal(err)
	}
	if err := checkPolicyDir(root, uid, dir, false); !isUntrusted(err) {
		t.Errorf("group-writable parent: got %v, want untrusted", err)
	}

	// A file where a folder should be.
	file := filepath.Join(root, "file")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := checkPolicyDir(root, uid, filepath.Join(file, "x"), true); !isUntrusted(err) {
		t.Errorf("file in the path: got %v, want untrusted", err)
	}
}

func TestWriteFileAtomicDoesNotFollowSymlinks(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(t.TempDir(), "shadow")
	const secret = "root:secret\n"
	if err := os.WriteFile(victim, []byte(secret), 0o600); err != nil {
		t.Fatal(err)
	}

	// The temporary name upstream used, pointing at the victim.
	path := filepath.Join(dir, "policies.json")
	if err := os.Symlink(victim, path+".tmp"); err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic(path, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := string(readAll(t, victim)); got != secret {
		t.Fatalf("victim overwritten through the .tmp symlink: %q", got)
	}
	if fi, err := os.Lstat(path); err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o644 {
		t.Fatalf("policies.json not written as a 0644 file: %v %v", fi, err)
	}

	// The target itself a symlink: it is replaced, not written through.
	link := filepath.Join(dir, "cert.pem")
	if err := os.Symlink(victim, link); err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic(link, []byte("cert"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := string(readAll(t, victim)); got != secret {
		t.Fatalf("victim overwritten through the target symlink: %q", got)
	}

	// No temporary files are left behind.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 { // policies.json, policies.json.tmp (the planted link), cert.pem
		t.Errorf("folder holds %d entries, want 3: %v", len(entries), entries)
	}
}

func TestReadFileNoFollow(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if data, err := readFileNoFollow(target); err != nil || string(data) != "x" {
		t.Errorf("regular file: %q %v", data, err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := readFileNoFollow(link); err == nil {
		t.Error("read through a symlink")
	}
	if _, err := readFileNoFollow(filepath.Join(dir, "missing")); !os.IsNotExist(err) {
		t.Errorf("missing file: got %v, want not exist", err)
	}
}

// A user who owns the Firefox install points its distribution folder at
// Chrome's policy folder. olm must leave Firefox alone rather than write its
// policy there.
func TestBrowserTrustSkipsSymlinkedDistribution(t *testing.T) {
	_, chrome, _, ff := fakeBrowsers(t)
	ca, err := LoadOrCreateCA(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mustMkdir(t, chrome.policyDir)
	planted := filepath.Join(chrome.policyDir, "policies.json")
	const plantedPolicy = `{"policies": {}}`
	if err := os.WriteFile(planted, []byte(plantedPolicy), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(chrome.policyDir, filepath.Join(ff.installDirs[0], "distribution")); err != nil {
		t.Fatal(err)
	}

	if err := installBrowserTrust(ca); err != nil {
		t.Fatal(err)
	}
	if got := string(readAll(t, planted)); got != plantedPolicy {
		t.Errorf("policies.json behind the symlink was rewritten: %q", got)
	}
	if _, err := os.Lstat(filepath.Join(chrome.policyDir, trustFileName+".pem")); err == nil {
		t.Error("certificate written through the symlinked folder")
	}
	if _, err := os.Lstat(filepath.Join(ff.etcDir, "policies.json")); err == nil {
		t.Error("created a policies.json in etcDir that would hide the distribution one")
	}
	// Chrome's own policy is still written.
	if _, err := os.Lstat(filepath.Join(chrome.policyDir, trustFileName+".json")); err != nil {
		t.Errorf("Chrome policy not written: %v", err)
	}

	// Removal does not touch it either.
	if err := removeBrowserTrust(); err != nil {
		t.Fatal(err)
	}
	if got := string(readAll(t, planted)); got != plantedPolicy {
		t.Errorf("policies.json behind the symlink was changed on removal: %q", got)
	}
}

// An install folder others can write to, with no policies.json in it, is
// passed over: the CA goes into the system-wide etcDir file instead.
func TestBrowserTrustPassesOverWritableInstall(t *testing.T) {
	_, _, _, ff := fakeBrowsers(t)
	ca, err := LoadOrCreateCA(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(ff.installDirs[0], 0o777); err != nil {
		t.Fatal(err)
	}
	if err := installBrowserTrust(ca); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(ff.installDirs[0], "distribution")); err == nil {
		t.Error("wrote into the writable install folder")
	}
	policyFile := filepath.Join(ff.etcDir, "policies.json")
	if got := firefoxInstallList(t, policyFile); len(got) != 1 {
		t.Errorf("Install = %v, want the CA in etcDir", got)
	}
}

// A policies.json that is a symlink is not read through or rewritten.
func TestBrowserTrustRefusesSymlinkedPolicyFile(t *testing.T) {
	_, _, _, ff := fakeBrowsers(t)
	ca, err := LoadOrCreateCA(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(t.TempDir(), "victim.json")
	const victimData = `{"policies": {"DisableTelemetry": true}}`
	if err := os.WriteFile(victim, []byte(victimData), 0o644); err != nil {
		t.Fatal(err)
	}
	mustMkdir(t, ff.etcDir)
	policyFile := filepath.Join(ff.etcDir, "policies.json")
	if err := os.Symlink(victim, policyFile); err != nil {
		t.Fatal(err)
	}
	if err := installBrowserTrust(ca); err == nil {
		t.Error("expected an error for a symlinked policies.json")
	}
	if got := readAll(t, victim); !bytes.Equal(got, []byte(victimData)) {
		t.Errorf("symlink target changed: %q", got)
	}
	if fi, err := os.Lstat(policyFile); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Error("symlinked policies.json was replaced")
	}
}
