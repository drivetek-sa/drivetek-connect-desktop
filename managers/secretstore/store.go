package secretstore

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/fosrl/newt/logger"
)

// Store persists each account's secrets: under ProgramData, encrypted with
// DPAPI as SYSTEM, on Windows; in root-only files on Linux.
type Store struct{}

func NewStore() *Store {
	return &Store{}
}

// Load returns secrets for the given OS user (Windows SID or Linux UID) and
// account user id. A file written before 1.5 is written again under the
// current DPAPI description.
// Missing files yield a zero-valued UserSecrets and no error.
func (s *Store) Load(windowsSID, userID string) (UserSecrets, error) {
	path, err := userSecretsPath(windowsSID, userID)
	if err != nil {
		return UserSecrets{}, err
	}
	ciphertext, err := readSecretsFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return UserSecrets{}, nil
		}
		return UserSecrets{}, err
	}
	plaintext, legacy, err := decrypt(ciphertext, windowsSID, userID)
	if err != nil {
		return UserSecrets{}, err
	}
	var secrets UserSecrets
	if err := json.Unmarshal(plaintext, &secrets); err != nil {
		return UserSecrets{}, err
	}
	if legacy {
		if err := s.write(windowsSID, userID, secrets); err != nil {
			logger.Error("Secrets: failed to write %s's secrets for user %s under the new name: %v", windowsSID, userID, err)
		} else {
			logger.Info("Secrets: moved %s's secrets for user %s to the new DPAPI name", windowsSID, userID)
		}
	}
	return secrets, nil
}

// Limits on what one OS user can make the privileged service store: the
// store is written as root/SYSTEM, outside that user's disk quota.
const (
	maxSecretLen       = 16 << 10 // a session token, OLM ID, secret or host
	maxAccountsPerUser = 64
)

// Save merges updates into stored secrets and writes atomically.
func (s *Store) Save(windowsSID, userID string, update SecretsUpdate) error {
	for _, v := range []string{update.Secrets.SessionToken, update.Secrets.OlmId, update.Secrets.OlmSecret, update.Secrets.OlmHost} {
		if len(v) > maxSecretLen {
			return errors.New("secret is too long")
		}
	}
	path, err := userSecretsPath(windowsSID, userID)
	if err != nil {
		return err
	}
	if _, err := os.Stat(path); os.IsNotExist(err) {
		entries, _ := os.ReadDir(filepath.Dir(path))
		n := 0
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), secretsFileSuffix) {
				n++
			}
		}
		if n >= maxAccountsPerUser {
			return fmt.Errorf("too many accounts saved (limit %d)", maxAccountsPerUser)
		}
	}
	current, err := s.Load(windowsSID, userID)
	if err != nil {
		return err
	}
	if update.SetSessionToken {
		current.SessionToken = update.Secrets.SessionToken
	}
	if update.SetOlmId {
		current.OlmId = update.Secrets.OlmId
	}
	if update.SetOlmSecret {
		current.OlmSecret = update.Secrets.OlmSecret
	}
	if update.SetOlmHost {
		current.OlmHost = update.Secrets.OlmHost
	}
	return s.write(windowsSID, userID, current)
}

// Delete clears selected fields; removes the file if no secrets remain.
func (s *Store) Delete(windowsSID, userID string, flags DeleteSecretsFlags) error {
	current, err := s.Load(windowsSID, userID)
	if err != nil {
		return err
	}
	if flags.SessionToken {
		current.SessionToken = ""
	}
	if flags.OlmCredentials {
		current.OlmId = ""
		current.OlmSecret = ""
		current.OlmHost = ""
	}
	if current.SessionToken == "" && current.OlmId == "" && current.OlmSecret == "" {
		path, err := userSecretsPath(windowsSID, userID)
		if err != nil {
			return err
		}
		return removeSecretsFile(path)
	}
	return s.write(windowsSID, userID, current)
}

func (s *Store) write(windowsSID, userID string, secrets UserSecrets) error {
	path, err := userSecretsPath(windowsSID, userID)
	if err != nil {
		return err
	}
	plaintext, err := json.Marshal(secrets)
	if err != nil {
		return err
	}
	if len(plaintext) == 0 {
		return errors.New("refusing to write empty secrets payload")
	}
	ciphertext, err := encrypt(plaintext, windowsSID, userID)
	if err != nil {
		return err
	}
	if err := writeLockedDownFile(path, ciphertext); err != nil {
		return err
	}
	return nil
}
