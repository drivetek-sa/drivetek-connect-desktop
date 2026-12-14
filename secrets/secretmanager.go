package secrets

import (
	"errors"

	"github.com/fosrl/newt/logger"
	"github.com/t1nk333r/drivetek-connect-desktop/config"
	"github.com/t1nk333r/drivetek-connect-desktop/managers/secretstore"
)

// SecretManager stores and retrieves secrets via the manager service (DPAPI files as SYSTEM).
type SecretManager struct{}

// NewSecretManager creates a new SecretManager instance.
func NewSecretManager() *SecretManager {
	return &SecretManager{}
}

func (sm *SecretManager) ensureReady() bool {
	if ipc == nil || !ipc.Ready() {
		logger.Error("Secret manager requires an active manager IPC connection")
		return false
	}
	return true
}

func (sm *SecretManager) load(userID string) (secretstore.UserSecrets, bool) {
	if !sm.ensureReady() {
		return secretstore.UserSecrets{}, false
	}
	secrets, err := ipc.GetUserSecrets(userID)
	if err != nil {
		logger.Error("Failed to load secrets for user %s: %v", userID, err)
		return secretstore.UserSecrets{}, false
	}
	return secrets, true
}

func (sm *SecretManager) saveUpdate(userID string, update secretstore.SecretsUpdate) bool {
	if !sm.ensureReady() {
		return false
	}
	logger.Debug("Secrets: IPC SaveUserSecrets() starting (userId=%s)", userID)
	if err := ipc.SaveUserSecrets(userID, update); err != nil {
		logger.Error("Failed to save secrets for user %s: %v", userID, err)
		return false
	}
	return true
}

func (sm *SecretManager) deleteFlags(userID string, flags secretstore.DeleteSecretsFlags) bool {
	if !sm.ensureReady() {
		return false
	}
	if err := ipc.DeleteUserSecrets(userID, flags); err != nil {
		logger.Error("Failed to delete secrets for user %s: %v", userID, err)
		return false
	}
	return true
}

// GetSessionToken retrieves the session token for the given user ID.
func (sm *SecretManager) GetSessionToken(userId string) (string, bool) {
	secrets, ok := sm.load(userId)
	if !ok || secrets.SessionToken == "" {
		return "", false
	}
	return secrets.SessionToken, true
}

// SaveSessionToken saves a session token for the given user ID.
func (sm *SecretManager) SaveSessionToken(userId string, token string) bool {
	return sm.saveUpdate(userId, secretstore.SecretsUpdate{
		Secrets:         secretstore.UserSecrets{SessionToken: token},
		SetSessionToken: true,
	})
}

// SaveOlmCredentials saves the OLM ID and secret for the given user ID, with
// host, the server that issued them.
func (sm *SecretManager) SaveOlmCredentials(userId, olmId, secret, host string) bool {
	return sm.saveUpdate(userId, secretstore.SecretsUpdate{
		Secrets: secretstore.UserSecrets{
			OlmId:     olmId,
			OlmSecret: secret,
			OlmHost:   host,
		},
		SetOlmId:     true,
		SetOlmSecret: true,
		SetOlmHost:   true,
	})
}

// errSecretsUnavailable is returned when the manager couldn't load or save
// a user's secrets.
var errSecretsUnavailable = errors.New("the manager couldn't read or save the secrets")

// BindLegacyOlmHost records host on the user's OLM credentials when they
// have none recorded, and reports whether it did. The error is set when the
// secrets couldn't be read or saved, so the caller can try again later.
func (sm *SecretManager) BindLegacyOlmHost(userId, host string) (bool, error) {
	secrets, ok := sm.load(userId)
	if !ok {
		return false, errSecretsUnavailable
	}
	if secrets.OlmId == "" || secrets.OlmHost != "" {
		return false, nil
	}
	if !sm.saveUpdate(userId, secretstore.SecretsUpdate{
		Secrets:    secretstore.UserSecrets{OlmHost: host},
		SetOlmHost: true,
	}) {
		return false, errSecretsUnavailable
	}
	return true, nil
}

// DeleteUnboundOlmCredentials deletes the user's OLM credentials when they
// have no server recorded and host would not be trusted with them
// (OlmHostMatches), and reports whether it did. Such credentials were saved
// before 1.7 for an account that has since been signed out; a server that now
// reports the same user ID is not known to be the one that issued them.
func (sm *SecretManager) DeleteUnboundOlmCredentials(userId, host string) bool {
	secrets, ok := sm.load(userId)
	if !ok || secrets.OlmId == "" || secrets.OlmHost != "" || OlmHostMatches("", host) {
		return false
	}
	return sm.DeleteOlmCredentials(userId)
}

// GetOlmCredentialsFor returns the user's OLM ID and secret when they were
// issued by host. Secrets are keyed by user ID alone, and a server chooses the
// user ID it reports, so without this check a server could claim another
// server's user and be handed that user's device credentials.
func (sm *SecretManager) GetOlmCredentialsFor(userId, host string) (olmId, secret string, ok bool) {
	secrets, found := sm.load(userId)
	if !found || secrets.OlmId == "" || secrets.OlmSecret == "" {
		return "", "", false
	}
	if !OlmHostMatches(secrets.OlmHost, host) {
		return "", "", false
	}
	return secrets.OlmId, secrets.OlmSecret, true
}

// OlmHostMatches reports whether credentials recorded for stored may be used
// with host. Credentials with no host recorded (saved before 1.7 for an
// account that has since been signed out; see
// auth.bindLegacyOlmCredentials) are only trusted for Drivetek's built-in
// server; anyone else gets theirs again from the server. Hosts are compared
// as config.SameServer does, so a non-ASCII lookalike never matches.
//
// The Drivetek Connect CLI applies the same rule to the olmHost the manager
// hands it (internal/companion in drivetek-connect-cli); keep them in step.
func OlmHostMatches(stored, host string) bool {
	if stored == "" {
		return config.IsDefaultServer(host)
	}
	// Also the same server moved from http to https (an http account signed
	// in again over https): EnsureOlmCredentials then records the https
	// address.
	return config.SameServerOrHTTPSUpgrade(stored, host)
}

// DeleteSessionToken removes a session token for a given user.
func (sm *SecretManager) DeleteSessionToken(userId string) bool {
	return sm.deleteFlags(userId, secretstore.DeleteSecretsFlags{SessionToken: true})
}

// DeleteOlmCredentials deletes both OLM ID and secret for the given user ID.
func (sm *SecretManager) DeleteOlmCredentials(userId string) bool {
	return sm.deleteFlags(userId, secretstore.DeleteSecretsFlags{OlmCredentials: true})
}
