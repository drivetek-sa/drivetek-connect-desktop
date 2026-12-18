package managers

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"
)

// The CLI install on each platform takes the latest release of the
// Drivetek Connect CLI (github.com/drivetek-sa/drivetek-connect-cli, binary
// drivetek-connect) from GitHub, checked against the release's SHA256SUMS,
// as the CLI's own install script does.
const (
	cliReleaseAPIURL      = "https://api.github.com/repos/drivetek-sa/drivetek-connect-cli/releases/latest"
	cliReleaseDownloadURL = "https://github.com/drivetek-sa/drivetek-connect-cli/releases/download"
	cliChecksumsAssetName = "SHA256SUMS"
	cliInstallerUserAgent = "drivetek-connect-cli-installer"
	maxChecksumsSize      = 64 * 1024
)

// cliTagPattern matches release tags, so a tag can't change the shape of the
// download URL.
var cliTagPattern = regexp.MustCompile(`^[0-9A-Za-z.+-]+$`)

type cliRelease struct {
	Version      string // the release tag
	AssetDigests map[string]string
}

func getLatestCLIRelease() (*cliRelease, error) {
	client := &http.Client{Timeout: 15 * time.Second}
	data, err := cliGet(client, cliReleaseAPIURL, "application/vnd.github+json", 256*1024)
	if err != nil {
		return nil, fmt.Errorf("failed to get the latest CLI release: %w", err)
	}
	var body struct {
		TagName string `json:"tag_name"`
	}
	if err := json.Unmarshal(data, &body); err != nil {
		return nil, fmt.Errorf("failed to decode the CLI release: %w", err)
	}
	if !cliTagPattern.MatchString(body.TagName) {
		return nil, fmt.Errorf("the latest CLI release has an invalid tag %q", body.TagName)
	}
	sums, err := cliGet(client, fmt.Sprintf("%s/%s/%s", cliReleaseDownloadURL, body.TagName, cliChecksumsAssetName),
		"application/octet-stream", maxChecksumsSize)
	if err != nil {
		return nil, fmt.Errorf("failed to get the CLI's checksums: %w", err)
	}
	return &cliRelease{Version: body.TagName, AssetDigests: parseSHA256Sums(string(sums))}, nil
}

// cliGet fetches url, refusing more than limit bytes.
func cliGet(client *http.Client, url, accept string, limit int64) ([]byte, error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", cliInstallerUserAgent)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, fmt.Errorf("%s returned %d: %s", url, resp.StatusCode, string(body))
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", url, limit)
	}
	return data, nil
}

// parseSHA256Sums reads sha256sum's output format: "<hex>  <name>" per line,
// with "*" before the name in binary mode.
func parseSHA256Sums(text string) map[string]string {
	digests := make(map[string]string)
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		digests[strings.TrimPrefix(fields[1], "*")] = strings.ToLower(fields[0])
	}
	return digests
}

// asset returns the download URL and published sha256 of the release asset
// called name. An asset without a published checksum isn't installed.
func (r *cliRelease) asset(name string) (url, digest string, err error) {
	digest = strings.ToLower(r.AssetDigests[name])
	if len(digest) != sha256.Size*2 {
		return "", "", fmt.Errorf("CLI %s has no published checksum for %s", r.Version, name)
	}
	if _, err := hex.DecodeString(digest); err != nil {
		return "", "", fmt.Errorf("CLI %s has an invalid checksum for %s", r.Version, name)
	}
	return fmt.Sprintf("%s/%s/%s", cliReleaseDownloadURL, r.Version, name), digest, nil
}

// downloadCLIAsset saves url to destPath, which it creates, and checks it
// against the published sha256. A file that doesn't match is removed.
func downloadCLIAsset(url, destPath, digest string) (err error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("failed to create download request: %w", err)
	}
	req.Header.Set("Accept", "application/octet-stream")
	req.Header.Set("User-Agent", cliInstallerUserAgent)

	client := &http.Client{Timeout: 5 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to download the CLI: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("CLI download failed with %d: %s", resp.StatusCode, string(body))
	}

	out, err := os.OpenFile(destPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("failed to create download file: %w", err)
	}
	defer func() {
		out.Close()
		if err != nil {
			os.Remove(destPath)
		}
	}()

	hash := sha256.New()
	if _, err := io.Copy(io.MultiWriter(out, hash), resp.Body); err != nil {
		return fmt.Errorf("failed to write download file: %w", err)
	}
	if err := out.Close(); err != nil {
		return fmt.Errorf("failed to write download file: %w", err)
	}
	if got := hex.EncodeToString(hash.Sum(nil)); got != digest {
		return errors.New("the downloaded CLI doesn't match its published checksum; it may be corrupted or tampered with")
	}
	return nil
}
