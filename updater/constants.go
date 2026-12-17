package updater

// releasePublicKeyBase64 is the base64-encoded Ed25519 public key used to verify update signatures.
// It is a variable only so a test build can swap it with -ldflags -X.
// Drivetek Connect signs its own update manifests; this is not Fossorial's key.
var releasePublicKeyBase64 = "RWRhBJ/PlCahGpDn/2Q1CDBrfhaGqq+CyO+cYzsz5YWQ2viJHvWehI7N"

const (
	// updateServerHost is GitHub Pages for the drivetek-connect-desktop fork; its
	// release workflow publishes the signed manifests there.
	updateServerHost = "drivetek-sa.github.io"
	// updateServerPort is the port number for the update server
	updateServerPort = 443
	// updateServerUseHttps indicates whether to use HTTPS
	updateServerUseHttps = true
)
