package updater

import (
	"fmt"
	"hash"
	"io"

	"golang.org/x/crypto/blake2b"
)

// maxManifestSize caps the signed manifest the updater downloads.
const maxManifestSize = 512 * 1024

// readLimited reads r to the end, failing rather than truncating when it
// holds more than limit bytes.
func readLimited(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("the response is larger than %d bytes", limit)
	}
	return data, nil
}

// checkHTTPStatus fails unless code is a 2xx success.
func checkHTTPStatus(code int) error {
	if code < 200 || code > 299 {
		return fmt.Errorf("the update server answered HTTP %d", code)
	}
	return nil
}

type DownloadProgress struct {
	Activity        string
	BytesDownloaded uint64
	BytesTotal      uint64
	Error           error
	Complete        bool
}

type progressHashWatcher struct {
	dp        *DownloadProgress
	c         chan DownloadProgress
	hashState hash.Hash
}

func (pm *progressHashWatcher) Write(p []byte) (int, error) {
	bytes := len(p)
	pm.dp.BytesDownloaded += uint64(bytes)
	if pm.c != nil {
		pm.c <- *pm.dp
	}
	pm.hashState.Write(p)
	return bytes, nil
}

type UpdateFound struct {
	name             string
	version          string
	hash             [blake2b.Size256]byte
	downloadLocation string // Can be empty (use default), a relative path, or a full URL
	manifest         []byte // The signed manifest the update was found in
}

// Name returns the filename of the update MSI
func (u *UpdateFound) Name() string {
	return u.name
}

// Version returns the version of the update, parsed from its filename
func (u *UpdateFound) Version() string {
	return u.version
}
