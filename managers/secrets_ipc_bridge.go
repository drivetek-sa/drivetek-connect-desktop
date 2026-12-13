package managers

import (
	"github.com/t1nk333r/drivetek-connect-desktop/managers/secretstore"
	"github.com/t1nk333r/drivetek-connect-desktop/secrets"
)

type secretsIPCBridge struct{}

func (secretsIPCBridge) Ready() bool {
	return IPCClientReady()
}

func (secretsIPCBridge) GetUserSecrets(userID string) (secretstore.UserSecrets, error) {
	return IPCClientGetUserSecrets(userID)
}

func (secretsIPCBridge) SaveUserSecrets(userID string, update secretstore.SecretsUpdate) error {
	return IPCClientSaveUserSecrets(userID, update)
}

func (secretsIPCBridge) DeleteUserSecrets(userID string, flags secretstore.DeleteSecretsFlags) error {
	return IPCClientDeleteUserSecrets(userID, flags)
}

func registerSecretsIPC() {
	secrets.SetIPCAPI(secretsIPCBridge{})
}
