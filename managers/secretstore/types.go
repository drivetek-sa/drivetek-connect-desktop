package secretstore

// UserSecrets holds one account's credentials for one OS user.
type UserSecrets struct {
	SessionToken string `json:"sessionToken,omitempty"`
	OlmId        string `json:"olmId,omitempty"`
	OlmSecret    string `json:"olmSecret,omitempty"`
	// OlmHost is the server that issued OlmId and OlmSecret. They are only
	// used with that server, so another server that reports the same user ID
	// can't get them. Empty for credentials saved before 1.7.
	OlmHost string `json:"olmHost,omitempty"`
}

// SecretsUpdate describes fields to merge when saving secrets.
type SecretsUpdate struct {
	Secrets UserSecrets

	SetSessionToken bool
	SetOlmId        bool
	SetOlmSecret    bool
	SetOlmHost      bool
}

// DeleteSecretsFlags selects which credential fields to remove.
type DeleteSecretsFlags struct {
	SessionToken   bool
	OlmCredentials bool
}
