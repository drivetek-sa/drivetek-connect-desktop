package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/t1nk333r/drivetek-connect-desktop/api"
	"github.com/t1nk333r/drivetek-connect-desktop/config"
	"github.com/t1nk333r/drivetek-connect-desktop/secrets"
	"github.com/t1nk333r/drivetek-connect-desktop/version"

	"github.com/fosrl/newt/logger"
)

// AuthError represents authentication-specific errors
type AuthError struct {
	Type AuthErrorType
}

type AuthErrorType int

const (
	AuthErrorTwoFactorRequired AuthErrorType = iota
	AuthErrorEmailVerificationRequired
	AuthErrorDeviceCodeExpired
	AuthErrorInvalidToken
	AuthErrorDeviceCodeClaimed
)

func (e *AuthError) Error() string {
	switch e.Type {
	case AuthErrorTwoFactorRequired:
		return "Two-factor authentication code required"
	case AuthErrorEmailVerificationRequired:
		return "Email verification required"
	case AuthErrorDeviceCodeExpired:
		return "Device code expired. Please try again."
	case AuthErrorInvalidToken:
		return "Invalid session token"
	case AuthErrorDeviceCodeClaimed:
		return "Another device used this sign-in code before this app could. " +
			"If you approved it, someone else may be signed in to your account: " +
			"changing your password signs out every other session. Then try again."
	default:
		return "Authentication error"
	}
}

// AuthManager manages authentication state and operations
type AuthManager struct {
	apiClient      *api.APIClient
	configManager  *config.ConfigManager
	accountManager *config.AccountManager
	secretManager  *secrets.SecretManager

	// State
	mu                         sync.RWMutex
	isAuthenticated            bool
	currentUser                *api.User
	currentOrg                 *api.Org
	organizations              []api.Org
	isInitializing             bool
	errorMessage               *string
	deviceAuthCode             *string
	deviceAuthLoginURL         *string
	serverInfo                 *api.ServerInfo
	isServerDown               bool
	sessionExpired             bool
	isDeviceAuthInProgress     bool
	startDeviceAuthImmediately bool
	// deviceAuthAttempt numbers sign-in attempts. An attempt changes the
	// device auth state above only while it is the latest one, so a canceled
	// attempt that is still finishing can't overwrite the next one's code.
	// ClearDeviceAuth also advances it.
	deviceAuthAttempt uint64
}

// NewAuthManager creates a new AuthManager instance
func NewAuthManager(
	apiClient *api.APIClient,
	configManager *config.ConfigManager,
	accountManager *config.AccountManager,
	secretManager *secrets.SecretManager,
) *AuthManager {
	return &AuthManager{
		apiClient:      apiClient,
		configManager:  configManager,
		accountManager: accountManager,
		secretManager:  secretManager,
		isInitializing: true,
	}
}

// Initialize loads session token from secrets and verifies authentication
func (am *AuthManager) Initialize() error {
	am.mu.Lock()
	am.isInitializing = true
	am.mu.Unlock()

	defer func() {
		am.mu.Lock()
		am.isInitializing = false
		am.mu.Unlock()
	}()

	am.bindLegacyOlmCredentials()

	activeAccount, _ := am.accountManager.ActiveAccount()
	if activeAccount != nil {
		logger.Debug("Auth: active account found (userId=%s), loading session token", activeAccount.UserID)
		// Load session token from secrets store via manager IPC
		token, found := am.secretManager.GetSessionToken(activeAccount.UserID)
		if found && token != "" {
			am.apiClient.SetEndpoint(activeAccount.Hostname, token)

			// Health check before fetching user/orgs
			_ = am.CheckHealthAndSetState()

			am.mu.RLock()
			serverDown := am.isServerDown
			am.mu.RUnlock()

			if serverDown {
				// Server is down, but keep authenticated state to show UI
				am.mu.Lock()
				am.isAuthenticated = true
				am.mu.Unlock()
				return nil
			}

			// Always fetch the latest user info to verify the user exists and update stored info
			user, err := am.apiClient.GetUser()
			if err != nil {
				var apiErr *api.APIError
				if errors.As(err, &apiErr) && (apiErr.Status == 401 || apiErr.Status == 403) {
					// Session expired; keep user in logged-in UI and show re-auth
					am.MarkSessionExpired()
					am.mu.Lock()
					am.isAuthenticated = true
					am.mu.Unlock()
					return nil
				}
				// Token is invalid or user doesn't exist, clear it
				am.mu.Lock()
				am.isAuthenticated = false
				am.mu.Unlock()
				return nil // Not an error, just not authenticated
			}
			// The session must still belong to this account; another user
			// would otherwise be saved and made active with its token.
			if err := CheckUserMatches(user, activeAccount.UserID); err != nil {
				am.MarkSessionExpired()
				am.mu.Lock()
				am.isAuthenticated = true
				msg := err.Error()
				am.errorMessage = &msg
				am.mu.Unlock()
				return nil
			}

			// Update account info with user data
			var username string
			if user.Username != nil {
				username = *user.Username
			}
			var name string
			if user.Name != nil {
				name = *user.Name
			}
			_ = am.accountManager.UpdateAccountUserInfo(activeAccount.UserID, username, name)

			// Update stored config with latest user info
			err = am.handleSuccessfulAuth(user, activeAccount.Hostname, token)
			return err
		}
		logger.Debug("Auth: no session token for active account")
	} else {
		logger.Debug("Auth: no active account")
	}

	am.mu.Lock()
	am.isAuthenticated = false
	am.mu.Unlock()
	return nil
}

// LoginWithDeviceAuth authenticates using device authentication flow
// The context can be used to cancel the polling operation
func (am *AuthManager) LoginWithDeviceAuth(ctx context.Context, hostnameOverride *string) error {
	am.mu.Lock()
	am.deviceAuthAttempt++
	attempt := am.deviceAuthAttempt
	am.isDeviceAuthInProgress = true
	am.mu.Unlock()
	// ifCurrent runs fn under the lock while this is the latest attempt and
	// ctx is live, and reports whether it ran.
	ifCurrent := func(fn func()) bool {
		am.mu.Lock()
		defer am.mu.Unlock()
		if am.deviceAuthAttempt != attempt || ctx.Err() != nil {
			return false
		}
		fn()
		return true
	}
	defer func() {
		am.mu.Lock()
		if am.deviceAuthAttempt == attempt {
			am.isDeviceAuthInProgress = false
		}
		am.mu.Unlock()
	}()

	// Log in with a client of its own, so the main client keeps the current
	// account's server and session until the new one is confirmed.
	loginHost := am.apiClient.CurrentBaseURL()
	if hostnameOverride != nil && *hostnameOverride != "" {
		loginHost = *hostnameOverride
	}
	// A new session must not travel over plain http.
	if err := api.ValidateServerURL(loginHost); err != nil {
		msg := err.Error()
		am.mu.Lock()
		am.errorMessage = &msg
		am.mu.Unlock()
		return err
	}
	loginClient := api.NewAPIClient(loginHost, "")
	loginClient.SetSessionCookieName(am.configManager.GetSessionCookieName())

	// Get friendly device name (e.g., "Windows Laptop" or "Windows Desktop")
	deviceName := config.GetFriendlyDeviceName()

	// Start device auth
	startResponse, err := loginClient.StartDeviceAuth(ctx, config.AppName+" "+version.OSDisplayName+" Client", &deviceName)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		ifCurrent(func() {
			msg := err.Error()
			am.errorMessage = &msg
		})
		return err
	}

	// Store code and URL for UI display, unless a newer attempt replaced
	// this one while the server answered.
	code := startResponse.Code
	loginURL := fmt.Sprintf("%s/auth/login/device", loginClient.CurrentBaseURL())

	if !ifCurrent(func() {
		am.deviceAuthCode = &code
		am.deviceAuthLoginURL = &loginURL
	}) {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return context.Canceled
	}

	// Poll for verification
	expiresAt := time.Now().Add(time.Duration(startResponse.ExpiresInSeconds) * time.Second)
	verified := false
	var sessionToken *string

	// Poll every second, like the macOS client, so approval shows up promptly.
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()

	// clearDeviceAuth clears this attempt's code; a newer attempt's stays.
	clearDeviceAuth := func() {
		am.mu.Lock()
		if am.deviceAuthAttempt == attempt {
			am.deviceAuthCode = nil
			am.deviceAuthLoginURL = nil
		}
		am.mu.Unlock()
	}
	seenPending := false

	for !verified && time.Now().Before(expiresAt) {
		select {
		case <-ctx.Done():
			// Context canceled, clear state and return
			clearDeviceAuth()
			return ctx.Err()
		case <-ticker.C:
			pollResponse, token, err := loginClient.PollDeviceAuth(ctx, code)
			if err != nil {
				if ctx.Err() != nil {
					continue // handled by the ctx.Done case
				}
				// The server answers 401 when the login that approved the
				// code is no longer valid, and deletes the code: stop with
				// its message. Anything else may pass, so keep polling.
				var apiErr *api.APIError
				if errors.As(err, &apiErr) && apiErr.Status == http.StatusUnauthorized {
					clearDeviceAuth()
					return err
				}
				continue
			}

			if pollResponse.Verified {
				verified = true
				if token != nil {
					sessionToken = token
				}
				continue
			}
			message := ""
			if pollResponse.Message != nil {
				message = *pollResponse.Message
			}
			switch pollOutcome(message, seenPending) {
			case pollExpired:
				clearDeviceAuth()
				return &AuthError{Type: AuthErrorDeviceCodeExpired}
			case pollClaimed:
				logger.Warn("Auth: the device code was claimed by another poller")
				clearDeviceAuth()
				return &AuthError{Type: AuthErrorDeviceCodeClaimed}
			case pollPending:
				seenPending = true
			}
		}
	}

	if !verified {
		clearDeviceAuth()
		return &AuthError{Type: AuthErrorDeviceCodeExpired}
	}

	if sessionToken == nil {
		return &AuthError{Type: AuthErrorInvalidToken}
	}

	// Get user info with the new session. The main client only moves to the
	// new server and session in handleSuccessfulAuth, once the login is
	// accepted, so a failure here leaves the current account as it was.
	loginClient.UpdateSessionToken(*sessionToken)
	user, err := loginClient.GetUser()
	if err != nil {
		ifCurrent(func() {
			msg := err.Error()
			am.errorMessage = &msg
		})
		return err
	}

	// Clear device auth UI state after successful auth
	clearDeviceAuth()
	// A canceled attempt doesn't switch accounts, even when approved.
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}

	return am.handleSuccessfulAuth(user, loginClient.CurrentBaseURL(), *sessionToken)
}

type devicePollOutcome int

const (
	pollPending devicePollOutcome = iota
	pollExpired
	pollClaimed
	pollUnknown
)

// pollOutcome reads an unverified poll answer. The server deletes a code
// when a poll exchanges it for a session, and only after it expires
// otherwise. So "Code not found" before expiry means another poller took
// the session, once this one has seen the code waiting. Before that it can
// be a read replica that hasn't caught up with the new code.
func pollOutcome(message string, seenPending bool) devicePollOutcome {
	switch {
	case strings.Contains(message, "expired"):
		return pollExpired
	case strings.Contains(message, "not found"):
		if seenPending {
			return pollClaimed
		}
		return pollUnknown
	default:
		return pollPending
	}
}

// Select an organization if there isn't one already. This happens
// only for account login and when switching accounts.
// Returns the selected organization's ID ("" when the user has none).
// This does NOT get persisted to the account store; callers
// persist it to the account store themselves.
// account is the account userID whose session is baseURL with sessionToken;
// its stored org is selected when it is still listed. The answer is applied
// only while that is still the current session (isCurrentLocked): one that
// arrives after a switch to another account would replace that account's
// organizations. ok is false when it wasn't applied or the organizations
// couldn't be listed: then the caller keeps the stored org rather than
// saving "" over it.
func (am *AuthManager) ensureOrgIsSelected(account *config.Account, userID, baseURL, sessionToken string) (orgID string, ok bool) {
	orgs, org, err := selectOrg(am.apiClient, userID, account)
	am.mu.Lock()
	defer am.mu.Unlock()
	if !am.isCurrentLocked(userID, baseURL, sessionToken) {
		logger.Debug("Auth: the account changed while its organizations were listed; ignoring the answer")
		return "", false
	}
	if err != nil {
		// Non-fatal error, continue with the stored org shown.
		am.organizations = []api.Org{}
		am.restoreCachedOrganizationLocked(account)
		return "", false
	}
	am.organizations = orgs
	am.currentOrg = org
	if org == nil {
		return "", true
	}
	return org.Id, true
}

// selectOrg lists userID's organizations with client and picks account's
// stored one, or the first when it has none or it is gone (nil when there are
// no organizations). It changes no state.
func selectOrg(client *api.APIClient, userID string, account *config.Account) ([]api.Org, *api.Org, error) {
	orgsResponse, err := client.ListUserOrgs(userID)
	if err != nil {
		logger.Error("Failed to load organizations: %v", err)
		return nil, nil, err
	}
	orgs := orgsResponse.Orgs
	if account != nil && account.OrgID != "" {
		for i := range orgs {
			if orgs[i].Id == account.OrgID {
				org := orgs[i]
				return orgs, &org, nil
			}
		}
	}
	if len(orgs) > 0 {
		org := orgs[0]
		return orgs, &org, nil
	}
	return orgs, nil, nil
}

// handleSuccessfulAuth handles successful authentication
func (am *AuthManager) handleSuccessfulAuth(user *api.User, hostname string, token string) error {
	// A server picks the user ID it reports. One that claims the ID of an
	// account saved for another server must not replace that account's
	// session (secrets are keyed by user ID).
	userID := userIDOf(user)
	if userID == "" {
		return errors.New("the server did not report a user ID")
	}
	existingAccount, existed := am.accountManager.Account(userID)
	if existed && !sameServerOrHTTPSUpgrade(existingAccount.Hostname, hostname) {
		logger.Warn("Auth: refusing sign-in: %s reported user ID %s, which belongs to the account on %s", hostname, userID, existingAccount.Hostname)
		return fmt.Errorf("this server reported the same account ID as your account on %s; sign out of that account first", existingAccount.Hostname)
	}

	// Ensure userId is set (map from Id if needed)
	if user.UserId == "" {
		user.UserId = user.Id
	}

	// Save the session before the client switches to it, so a failure leaves
	// the client on the account it was using.
	if !am.secretManager.SaveSessionToken(user.UserId, token) {
		logger.Error("Auth: SaveSessionToken() failed (userId=%s)", user.UserId)
		return fmt.Errorf("failed to save session token")
	}

	// Credentials with no server recorded under a user ID that had no
	// account belong to an account signed out before 1.7, not necessarily
	// on this server: this one may only be reporting the same user ID.
	if !existed && am.secretManager.DeleteUnboundOlmCredentials(user.UserId, hostname) {
		logger.Info("Auth: deleted OLM credentials of a signed-out account with no server recorded (userId=%s)", user.UserId)
	}

	// The new account's organizations come from a client of its own. The
	// main client moves only below, together with the active account, so
	// nothing sees the new session under the previous account (a check of
	// the previous account's user would expire the new session).
	client := api.NewAPIClient(hostname, token)
	client.SetSessionCookieName(am.configManager.GetSessionCookieName())
	var prev *config.Account
	if existed {
		prev = &existingAccount
	}
	orgs, org, orgErr := selectOrg(client, user.UserId, prev)
	selectedOrgID := ""
	if org != nil {
		selectedOrgID = org.Id
	} else if orgErr != nil && prev != nil {
		// Keep the stored organization until the server can list them.
		selectedOrgID = prev.OrgID
	}

	var username string
	if user.Username != nil {
		username = *user.Username
	}

	var name string
	if user.Name != nil {
		name = *user.Name
	}

	newAccount := config.Account{
		UserID:   user.UserId,
		Email:    user.Email,
		OrgID:    selectedOrgID,
		Username: username,
		Name:     name,
		Hostname: client.CurrentBaseURL(),
	}

	// Move the client, the active account and the per-session state in one
	// step under am.mu, which MarkSessionExpiredFor and
	// MarkSessionExpiredForAccount take to check the session is current.
	am.mu.Lock()
	_ = am.accountManager.AddAccount(newAccount)
	am.apiClient.SetEndpoint(hostname, token)
	_ = am.accountManager.SetActiveUser(user.UserId)
	am.currentUser = user
	if orgErr != nil {
		am.organizations = []api.Org{}
		am.currentOrg = nil
		am.restoreCachedOrganizationLocked(&newAccount)
	} else {
		am.organizations = orgs
		am.currentOrg = org
	}
	am.isAuthenticated = true
	am.sessionExpired = false
	am.startDeviceAuthImmediately = false
	am.mu.Unlock()

	// Fetch server info after successful authentication
	_ = am.fetchServerInfo()

	return nil
}

// sameServerOrHTTPSUpgrade reports whether a sign-in to newHost may replace
// the saved account on savedHost: the same server, or the same address moved
// from http:// to https://, which is how an account saved with plain http
// moves to https.
func sameServerOrHTTPSUpgrade(savedHost, newHost string) bool {
	return config.SameServerOrHTTPSUpgrade(savedHost, newHost)
}

// userIDOf is the user's ID as the server reports it (userId, or id).
func userIDOf(user *api.User) string {
	if user == nil {
		return ""
	}
	if user.UserId != "" {
		return user.UserId
	}
	return user.Id
}

// ErrUserMismatch is returned when the server answers with a different user
// than the account whose session was sent.
var ErrUserMismatch = errors.New("the server reported a different user for this account; sign in again")

// CheckUserMatches returns ErrUserMismatch unless user is the account
// userID. A server picks the user it reports, so its answer must not replace
// the account the app has saved for that session.
func CheckUserMatches(user *api.User, userID string) error {
	if got := userIDOf(user); got == "" || got != userID {
		logger.Warn("Auth: the server reported user %q for the session of account %s", got, userID)
		return ErrUserMismatch
	}
	if user.UserId == "" {
		user.UserId = user.Id
	}
	return nil
}

// MarkSessionExpired sets the session-expired state so the UI shows re-auth and disables connect.
// Called from the tunnel layer (on session-expired error codes) and wherever the
// current session is known to be refused.
// The last selected org stays visible from the locally cached account org id.
func (am *AuthManager) MarkSessionExpired() {
	am.mu.Lock()
	defer am.mu.Unlock()
	am.markSessionExpiredLocked()
}

// MarkSessionExpiredFor is MarkSessionExpired for a 401 to a request sent to
// baseURL with sessionToken. It does nothing when the API client has moved to
// another server or session since (a sign-in or account switch), and makes
// that check under am.mu, which sign-in and account switches hold when they
// clear the expired state after moving the client.
func (am *AuthManager) MarkSessionExpiredFor(baseURL, sessionToken string) {
	am.mu.Lock()
	defer am.mu.Unlock()
	if curBase, curToken := am.apiClient.Endpoint(); curBase != baseURL || curToken != sessionToken {
		logger.Debug("Auth: ignoring a 401 for a session the client no longer uses")
		return
	}
	am.markSessionExpiredLocked()
}

// MarkSessionExpiredForAccount is MarkSessionExpiredFor for a request made
// for the account userID: it also does nothing once another account is
// active. Sign-in and account switches move the client and the active
// account together under am.mu, so a check of one account's user can't
// expire the session of the account taking its place.
func (am *AuthManager) MarkSessionExpiredForAccount(userID, baseURL, sessionToken string) {
	am.mu.Lock()
	defer am.mu.Unlock()
	if !am.isCurrentLocked(userID, baseURL, sessionToken) {
		logger.Debug("Auth: ignoring a refused session of an account that is no longer current (userId=%s)", userID)
		return
	}
	am.markSessionExpiredLocked()
}

// CurrentSession returns the active account's user ID and the server and
// session token the API client uses, read together. A caller that acts on
// the answer to a request later passes them to MarkSessionExpiredForAccount
// or UpdateCurrentUserFor, which do nothing once they are no longer
// current.
func (am *AuthManager) CurrentSession() (userID, baseURL, sessionToken string) {
	am.mu.RLock()
	defer am.mu.RUnlock()
	baseURL, sessionToken = am.apiClient.Endpoint()
	return am.accountManager.GetActiveUserID(), baseURL, sessionToken
}

// isCurrentLocked reports whether userID is the active account and the API
// client still uses baseURL with sessionToken. Caller must hold am.mu.
func (am *AuthManager) isCurrentLocked(userID, baseURL, sessionToken string) bool {
	if curBase, curToken := am.apiClient.Endpoint(); curBase != baseURL || curToken != sessionToken {
		return false
	}
	return am.accountManager.GetActiveUserID() == userID
}

func (am *AuthManager) markSessionExpiredLocked() {
	am.sessionExpired = true
	am.errorMessage = nil
	if account, err := am.accountManager.ActiveAccount(); err == nil {
		am.restoreCachedOrganizationLocked(account)
	}
}

// restoreCachedOrganizationLocked sets currentOrg from the locally cached account org ID
// when the server is unreachable or the session is expired. Keeps a known display name
// when the id already matches. Caller must hold am.mu.
func (am *AuthManager) restoreCachedOrganizationLocked(account *config.Account) {
	if account == nil || account.OrgID == "" {
		return
	}
	if am.currentOrg == nil || am.currentOrg.Id != account.OrgID {
		am.currentOrg = &api.Org{Id: account.OrgID, Name: account.OrgID}
	}
	if am.currentOrg == nil || am.currentOrg.Id != account.OrgID {
		return
	}
	for _, org := range am.organizations {
		if org.Id == account.OrgID {
			return
		}
	}
	am.organizations = append(am.organizations, *am.currentOrg)
}

// RefreshOrganizations refreshes the list of organizations. The answer is
// applied only if the account and session it was asked for are still the
// current ones: after a switch it would replace the new account's
// organizations, and clear its selected org.
func (am *AuthManager) RefreshOrganizations() error {
	am.mu.RLock()
	authenticated := am.isAuthenticated
	userId := ""
	if am.currentUser != nil {
		userId = am.currentUser.UserId
	}
	baseURL, sessionToken := am.apiClient.Endpoint()
	am.mu.RUnlock()

	// Only refresh if authenticated and user ID is available
	if !authenticated || userId == "" {
		return nil
	}

	orgsResponse, err := am.apiClient.ListUserOrgs(userId)
	if err != nil {
		logger.Error("Failed to refresh organizations in background: %v", err)
		return err
	}

	am.mu.Lock()
	if !am.isCurrentLocked(userId, baseURL, sessionToken) {
		am.mu.Unlock()
		logger.Debug("Auth: the account changed while its organizations were refreshed; ignoring the answer")
		return nil
	}
	newOrgs := orgsResponse.Orgs
	currentOrgId := ""
	if am.currentOrg != nil {
		currentOrgId = am.currentOrg.Id
	}

	// Preserve current org selection if it still exists in the new list
	if currentOrgId != "" {
		found := false
		for _, org := range newOrgs {
			if org.Id == currentOrgId {
				am.currentOrg = &org
				found = true
				break
			}
		}

		if !found {
			// Current org no longer exists, clear selection
			am.currentOrg = nil
			if activeAccount, _ := am.accountManager.ActiveAccount(); activeAccount != nil {
				_ = am.accountManager.SetUserOrganization(activeAccount.UserID, "")
			}
		}
	} else if activeAccount, _ := am.accountManager.ActiveAccount(); activeAccount != nil && activeAccount.OrgID != "" {
		// Restore selection from the cached account org after an offline startup
		for _, org := range newOrgs {
			if org.Id == activeAccount.OrgID {
				am.currentOrg = &org
				break
			}
		}
	}

	// Update organizations list
	am.organizations = newOrgs
	am.mu.Unlock()

	logger.Debug("Organizations refreshed successfully: %d orgs", len(newOrgs))
	return nil
}

// RefreshFromMyDevice refreshes user info, organizations, and authentication status from MyDevice API
func (am *AuthManager) RefreshFromMyDevice(olmId string) error {
	am.mu.RLock()
	authenticated := am.isAuthenticated
	userId := ""
	if am.currentUser != nil {
		userId = am.currentUser.UserId
	}
	am.mu.RUnlock()

	// Only refresh if authenticated and user ID is available
	if !authenticated || userId == "" {
		return nil
	}

	// Get MyDevice data
	myDevice, err := am.apiClient.GetMyDevice(olmId)
	if err != nil {
		logger.Error("Failed to refresh from MyDevice: %v", err)
		// If we get an unauthorized error, user might be logged out
		if apiErr, ok := err.(*api.APIError); ok && apiErr.Status == 401 {
			logger.Info("Session expired, clearing authentication")
			am.mu.Lock()
			am.isAuthenticated = false
			am.mu.Unlock()
		}
		return err
	}

	am.mu.Lock()
	defer am.mu.Unlock()

	// Update user info
	if myDevice.User.UserId != "" {
		// Update current user if it matches
		if am.currentUser != nil && am.currentUser.UserId == myDevice.User.UserId {
			am.currentUser.Email = myDevice.User.Email
			am.currentUser.Username = myDevice.User.Username
			am.currentUser.Name = myDevice.User.Name
		}
	}

	// Convert ResponseOrg to Org and update organizations
	newOrgs := make([]api.Org, 0, len(myDevice.Orgs))
	currentOrgId := ""
	if am.currentOrg != nil {
		currentOrgId = am.currentOrg.Id
	}

	for _, responseOrg := range myDevice.Orgs {
		org := api.Org{
			Id:   responseOrg.OrgId,
			Name: responseOrg.OrgName,
		}
		newOrgs = append(newOrgs, org)

		// Preserve current org selection if it still exists
		if currentOrgId != "" && org.Id == currentOrgId {
			am.currentOrg = &org
		}
	}

	// If current org no longer exists, clear selection
	if currentOrgId != "" && am.currentOrg != nil && am.currentOrg.Id != currentOrgId {
		am.currentOrg = nil
		_ = am.accountManager.SetUserOrganization(am.currentUser.UserId, "")
	}

	// Update organizations list
	am.organizations = newOrgs

	// Ensure authentication is still set (should be true if we got here)
	am.isAuthenticated = true

	logger.Info("Refreshed from MyDevice")
	return nil
}

// GetOlmId gets the OLM ID for the current user
func (am *AuthManager) GetOlmId() (string, bool) {
	am.mu.RLock()
	userId := ""
	if am.currentUser != nil {
		userId = am.currentUser.UserId
	}
	am.mu.RUnlock()

	if userId == "" {
		return "", false
	}

	olmId, _, ok := am.secretManager.GetOlmCredentialsFor(userId, am.accountHost(userId))
	return olmId, ok
}

// bindLegacyOlmCredentials records, for each saved account, its server on
// OLM credentials saved before the server was recorded. Until now the only
// account a user ID could have is the one saved, so those credentials are its
// own. Credentials whose account was signed out stay unbound and are only
// trusted for the built-in server (secrets.OlmHostMatches).
//
// It runs once, as a migration recorded by legacyOlmMigrationMarker: only
// the accounts saved when it first runs are known to own those credentials.
// Run again, it would bind a signed-out account's credentials to whatever
// server later signed in under the same user ID.
func (am *AuthManager) bindLegacyOlmCredentials() {
	marker := legacyOlmMigrationMarker()
	if marker == "" {
		return
	}
	if _, err := os.Lstat(marker); err == nil {
		return
	}
	done := true
	for userID, acc := range am.accountManager.AccountsSnapshot() {
		if acc.Hostname == "" {
			continue
		}
		bound, err := am.secretManager.BindLegacyOlmHost(userID, acc.Hostname)
		if err != nil {
			// Try again at the next start.
			logger.Warn("Auth: could not record the server of saved OLM credentials (userId=%s): %v", userID, err)
			done = false
			continue
		}
		if bound {
			logger.Info("Auth: recorded the server of saved OLM credentials (userId=%s)", userID)
		}
	}
	if !done {
		return
	}
	if err := os.MkdirAll(filepath.Dir(marker), 0o700); err != nil {
		logger.Warn("Auth: could not record the OLM credentials migration: %v", err)
		return
	}
	if err := os.WriteFile(marker, []byte("1\n"), 0o600); err != nil {
		logger.Warn("Auth: could not record the OLM credentials migration: %v", err)
	}
}

// legacyOlmMigrationMarker is the file whose presence records that
// bindLegacyOlmCredentials has run for this OS user.
var legacyOlmMigrationMarker = func() string {
	dir := config.UserDataDir()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "olm-host-migrated")
}

// accountHost returns the server of the saved account userId, or the API
// client's current server when there is no such account yet.
func (am *AuthManager) accountHost(userId string) string {
	if acc, ok := am.accountManager.Account(userId); ok && acc.Hostname != "" {
		return acc.Hostname
	}
	return am.apiClient.CurrentBaseURL()
}

// CheckOrgAccess checks if the user has access to an organization
func (am *AuthManager) CheckOrgAccess(orgId string) (bool, error) {
	// First, try to fetch the org to check access
	_, err := am.apiClient.GetOrg(orgId)
	if err == nil {
		return true, nil
	}

	// Check if it's an unauthorized error
	apiErr, ok := err.(*api.APIError)
	if !ok {
		return false, err
	}

	if apiErr.Type == api.ErrorTypeHTTPError && (apiErr.Status == 401 || apiErr.Status == 403) {
		// Try to get org policy to understand why access was denied
		am.mu.RLock()
		userId := ""
		if am.currentUser != nil {
			userId = am.currentUser.UserId
		}
		am.mu.RUnlock()

		if userId != "" {
			policyResponse, err := am.apiClient.CheckOrgUserAccess(orgId, userId)
			if err == nil {
				// Check if access is denied and show error message
				if !policyResponse.Allowed {
					// Get hostname for the resolution URL
					var hostname string
					if activeAccount, _ := am.accountManager.ActiveAccount(); activeAccount != nil {
						hostname = activeAccount.Hostname
					} else {
						// Ideally this should never happen, but use a safe fallback
						// just in case.
						hostname = config.DefaultHostname
					}

					resolutionURL := fmt.Sprintf("%s/%s", hostname, orgId)

					// Always use fallback message format
					fallbackMsg := "Access denied due to organization policy violations."
					if policyResponse.Error != nil && *policyResponse.Error != "" {
						fallbackMsg = fmt.Sprintf("Access denied: %s", *policyResponse.Error)
					}
					fallbackMsg += fmt.Sprintf("\n\nSee more and resolve the issues by visiting: %s", resolutionURL)
					return false, errors.New(fallbackMsg)
				}

				// Return false with a descriptive error (shouldn't reach here if Allowed is true)
				return false, fmt.Errorf("org policy preventing access to this org")
			}
		}

		// Return false with generic unauthorized message
		return false, errors.New("unauthorized access to this org. Contact your admin")
	}

	// Some other error occurred
	return false, err
}

// SelectOrganization selects an organization
func (am *AuthManager) SelectOrganization(org *api.Org) error {
	am.mu.RLock()
	user := am.currentUser
	am.mu.RUnlock()
	if user == nil {
		return errors.New("not signed in")
	}

	// First check org access
	hasAccess, err := am.CheckOrgAccess(org.Id)
	if err != nil || !hasAccess {
		return err
	}

	// If access is granted, proceed with selecting the org
	am.mu.Lock()
	am.currentOrg = org
	am.mu.Unlock()

	// Save selected org to accounts store
	userID := user.UserId

	if err := am.accountManager.SetUserOrganization(userID, org.Id); err != nil {
		logger.Warn("failed to persist selected account to store: %v", err)
	}

	return nil
}

// savedServerRefusedError tells the user what to do about a saved account
// whose server address is no longer accepted.
func savedServerRefusedError(host string) error {
	for _, r := range host {
		if r > unicode.MaxASCII {
			return fmt.Errorf("this account's server address (%s) has non-ASCII characters, which are no longer accepted; sign in again with the server's address in punycode, where each non-ASCII part is written as xn--…", host)
		}
	}
	return fmt.Errorf("this account's server address (%s) is no longer accepted; sign in again with the server's https:// address", host)
}

// EnsureOlmCredentials ensures OLM credentials exist for the user
func (am *AuthManager) EnsureOlmCredentials(userId string) error {
	host := am.accountHost(userId)
	// An account saved by an earlier version can have an address that is no
	// longer accepted, such as an internationalized name in Unicode, which
	// would otherwise match no server below and fail with a generic error.
	if host != "" && !config.IsServerAddress(host) {
		logger.Error("Auth: not ensuring OLM credentials: account server %q is not an accepted address (userId=%s)", host, userId)
		return savedServerRefusedError(host)
	}
	// Everything below talks to the API client's server and records host as
	// the credentials' server, so the two must be the same.
	if current := am.apiClient.CurrentBaseURL(); !config.SameServer(host, current) {
		logger.Error("Auth: not ensuring OLM credentials: account server %s is not the client's %s (userId=%s)", host, current, userId)
		return fmt.Errorf("this account's server (%s) is not the one the app is connected to; switch to the account again", host)
	}
	if olmIdString, olmSecret, found := am.secretManager.GetOlmCredentialsFor(userId, host); found {
		olm, err := am.apiClient.GetUserOlm(userId, olmIdString, nil)
		switch {
		case err == nil && olm != nil && olm.OlmId == olmIdString:
			logger.Info("Auth: OLM credentials verified (userId=%s)", userId)
			// Record the server for credentials saved before it was.
			am.secretManager.SaveOlmCredentials(userId, olmIdString, olmSecret, host)
			return nil
		case err == nil && olm != nil:
			logger.Error("Auth: OLM ID mismatch (userId=%s, server=%s, stored=%s)", userId, olm.OlmId, olmIdString)
			am.secretManager.DeleteOlmCredentials(userId)
		case isNotFoundError(err):
			logger.Warn("Auth: stored OLM no longer exists on server, discarding (userId=%s, olmId=%s)", userId, olmIdString)
			am.secretManager.DeleteOlmCredentials(userId)
		default:
			logger.Warn("Auth: could not verify OLM credentials, keeping stored credentials (userId=%s): %v", userId, err)
			return nil
		}
	}

	logger.Info("Auth: no local OLM credentials, using manager fingerprint (userId=%s)", userId)
	if devicePostureIPC == nil {
		logger.Error("Auth: device posture IPC not registered (userId=%s)", userId)
		return errors.New("device posture IPC is not connected")
	}
	platformFingerprint, err := devicePostureIPC.PlatformFingerprint()
	if err != nil {
		logger.Error("Auth: failed to get device fingerprint from manager (userId=%s): %v", userId, err)
		return fmt.Errorf("failed to get device fingerprint from manager: %w", err)
	}

	recoveredCreds, err := am.apiClient.RecoverOlmFromFingerprint(userId, platformFingerprint)
	if err == nil {
		saved := am.secretManager.SaveOlmCredentials(userId, recoveredCreds.OlmID, recoveredCreds.Secret, host)
		if !saved {
			return errors.New("failed to save OLM credentials")
		}
		logger.Info("Auth: recovered OLM credentials (userId=%s)", userId)
		return nil
	}
	if !isNotFoundError(err) {
		logger.Error("Auth: failed to recover OLM from fingerprint (userId=%s): %v", userId, err)
		return fmt.Errorf("failed to recover OLM: %w", err)
	}
	logger.Info("Auth: no OLM matches this device fingerprint, creating a new one (userId=%s)", userId)

	deviceName := config.GetFriendlyDeviceName()
	olmResponse, err := am.apiClient.CreateOlm(userId, deviceName)
	if err != nil {
		logger.Error("Auth: failed to create OLM (userId=%s): %v", userId, err)
		return fmt.Errorf("failed to create OLM: %w", err)
	}

	saved := am.secretManager.SaveOlmCredentials(userId, olmResponse.OlmId, olmResponse.Secret, host)
	if !saved {
		return errors.New("failed to save OLM credentials")
	}

	logger.Info("Auth: created OLM credentials (userId=%s, olmId=%s)", userId, olmResponse.OlmId)
	return nil
}

func isNotFoundError(err error) bool {
	var apiErr *api.APIError
	return errors.As(err, &apiErr) && apiErr.Type == api.ErrorTypeHTTPError && apiErr.Status == 404
}

func (am *AuthManager) SwitchAccount(userID string) error {
	accountToSwitchTo, exists := am.accountManager.Account(userID)
	if !exists {
		return errors.New("account does not exist")
	}

	token, found := am.secretManager.GetSessionToken(accountToSwitchTo.UserID)
	if !found || token == "" {
		return errors.New("session token does not exist for this user")
	}

	// Step 1: Switch locally first (optimistic switch). The client moves
	// first, and with the active account and the per-session state in one
	// step under am.mu (see MarkSessionExpiredForAccount), so nothing sees
	// this account with the previous account's session.
	am.mu.Lock()
	am.apiClient.SetEndpoint(accountToSwitchTo.Hostname, token)
	_ = am.accountManager.SetActiveUser(userID)
	baseURL, sessionToken := am.apiClient.Endpoint()

	// Step 2: Clear user data and per-session state immediately
	am.currentUser = nil
	am.currentOrg = nil
	am.organizations = []api.Org{}
	am.serverInfo = nil // Clear server info to avoid showing stale data
	am.isAuthenticated = true
	am.isServerDown = false
	am.errorMessage = nil
	am.sessionExpired = false
	am.mu.Unlock()

	// Step 3: Validate with server (health check, fetch user, select org, fetch server info)
	_ = am.CheckHealthAndSetState()

	am.mu.RLock()
	serverDown := am.isServerDown
	am.mu.RUnlock()

	if serverDown {
		// Server is down, but account is switched - show error but don't revert.
		// CheckHealthAndSetState already restored the cached org for display.
		logger.Warn("Server appears to be down after account switch")
		return nil
	}

	// Fetch user data
	user, err := am.apiClient.GetUser()
	if err != nil {
		var apiErr *api.APIError
		if errors.As(err, &apiErr) && (apiErr.Status == 401 || apiErr.Status == 403) {
			am.MarkSessionExpiredForAccount(userID, baseURL, sessionToken)
		} else {
			am.mu.Lock()
			// Only while this account is still the one switched to.
			if am.isCurrentLocked(userID, baseURL, sessionToken) {
				msg := err.Error()
				am.errorMessage = &msg
				am.restoreCachedOrganizationLocked(&accountToSwitchTo)
			}
			am.mu.Unlock()
		}
		logger.Error("Failed to fetch user after account switch: %v", err)
		return nil
	}
	// The server must report the account being switched to, or its answer
	// (and its orgs) would show under this account: ask to sign in again.
	// Not when the user has moved on to another account (or signed in)
	// since: the answer is then about an account no longer current.
	if err := CheckUserMatches(user, userID); err != nil {
		am.mu.Lock()
		if am.isCurrentLocked(userID, baseURL, sessionToken) {
			am.markSessionExpiredLocked()
			msg := err.Error()
			am.errorMessage = &msg
		}
		am.mu.Unlock()
		return err
	}

	// Update account info with user data
	var username string
	if user.Username != nil {
		username = *user.Username
	}
	var name string
	if user.Name != nil {
		name = *user.Name
	}
	_ = am.accountManager.UpdateAccountUserInfo(userID, username, name)

	// The rest applies only while this is still the account switched to.
	if !am.UpdateCurrentUserFor(userID, baseURL, sessionToken, user) {
		logger.Debug("Auth: the account changed again during the switch; leaving it")
		return nil
	}

	// Select organization. Without an answer the stored one stays.
	if selectedOrgID, ok := am.ensureOrgIsSelected(&accountToSwitchTo, userID, baseURL, sessionToken); ok {
		_ = am.accountManager.SetUserOrganization(userID, selectedOrgID)
	}

	// Fetch server info
	_ = am.fetchServerInfo()

	return nil
}

// Logout logs out the current user
func (am *AuthManager) Logout() error {
	// Try to call logout endpoint (ignore errors)
	_ = am.apiClient.Logout()

	userID := am.accountManager.GetActiveUserID()

	// Find the account to switch to afterwards: the first remaining one by
	// name, as the macOS client does.
	nextAccountID := am.nextAccountAfter(userID)

	// Clear local data
	am.apiClient.UpdateSessionToken("")

	am.mu.Lock()
	am.isAuthenticated = false
	am.currentOrg = nil
	am.organizations = []api.Org{}
	am.errorMessage = nil
	am.deviceAuthCode = nil
	am.deviceAuthLoginURL = nil
	am.mu.Unlock()

	_ = am.secretManager.DeleteSessionToken(userID)
	// for backward compatibility with old servers so we dont recreate the olm
	// we are keeping this commented out for now so we dont remove the olm
	// _ = am.secretManager.DeleteOlmCredentials(userID)

	_ = am.accountManager.RemoveAccount(userID)

	// Auto-select next available account if one exists
	if nextAccountID != "" {
		// Check if the account still exists (it should, since we got it before removal)
		if am.accountManager.HasAccount(nextAccountID) {
			// Switch to the next available account
			if err := am.SwitchAccount(nextAccountID); err != nil {
				logger.Warn("Failed to auto-switch to next account after logout: %v", err)
				// Don't return error - logout was successful, auto-switch is just a convenience
			}
		}
	}

	return nil
}

// nextAccountAfter returns the first account other than userID, ordered by
// display name, or "" when there is none.
func (am *AuthManager) nextAccountAfter(userID string) string {
	var next *config.Account
	for id, account := range am.accountManager.AccountsSnapshot() {
		if id == userID {
			continue
		}
		account := account
		if next == nil || strings.ToLower(AccountDisplayName(&account)) < strings.ToLower(AccountDisplayName(next)) {
			next = &account
		}
	}
	if next == nil {
		return ""
	}
	return next.UserID
}

// HasSession reports whether a session token is stored for the account.
func (am *AuthManager) HasSession(userID string) bool {
	_, ok := am.secretManager.GetSessionToken(userID)
	return ok
}

// DeleteAccount signs out of an account and removes it. The active account
// goes through Logout, which switches to the next account. Any other account
// is removed locally and signed out on its server in the background.
func (am *AuthManager) DeleteAccount(userID string) error {
	if userID == am.accountManager.GetActiveUserID() {
		return am.Logout()
	}
	account, ok := am.accountManager.Account(userID)
	if !ok {
		return nil
	}
	if token, ok := am.secretManager.GetSessionToken(userID); ok && account.Hostname != "" {
		client := api.NewAPIClient(account.Hostname, token)
		client.SetSessionCookieName(am.configManager.GetSessionCookieName())
		go func() { _ = client.Logout() }()
	}
	_ = am.secretManager.DeleteSessionToken(userID)
	return am.accountManager.RemoveAccount(userID)
}

// CheckHealthAndSetState performs a health check and updates the server down state
func (am *AuthManager) CheckHealthAndSetState() error {
	healthy, err := am.apiClient.CheckHealth()
	if err != nil {
		// Network error means server is down
		am.mu.Lock()
		am.isServerDown = true
		msg := "The server appears to be down."
		am.errorMessage = &msg
		if account, accErr := am.accountManager.ActiveAccount(); accErr == nil {
			am.restoreCachedOrganizationLocked(account)
		}
		am.mu.Unlock()
		return err
	}

	am.mu.Lock()
	if !healthy {
		am.isServerDown = true
		msg := "The server appears to be down."
		am.errorMessage = &msg
		if account, accErr := am.accountManager.ActiveAccount(); accErr == nil {
			am.restoreCachedOrganizationLocked(account)
		}
	} else {
		am.isServerDown = false
		am.errorMessage = nil
	}
	am.mu.Unlock()

	return nil
}

// fetchServerInfo fetches and stores server information
func (am *AuthManager) fetchServerInfo() error {
	serverInfo, err := am.apiClient.GetServerInfo()
	if err != nil {
		// Non-fatal error, just log it
		logger.Error("Failed to fetch server info: %v", err)
		return err
	}

	am.mu.Lock()
	am.serverInfo = serverInfo
	am.mu.Unlock()

	return nil
}

// Getters for state (thread-safe)

func (am *AuthManager) IsAuthenticated() bool {
	am.mu.RLock()
	defer am.mu.RUnlock()
	return am.isAuthenticated
}

func (am *AuthManager) CurrentUser() *api.User {
	am.mu.RLock()
	defer am.mu.RUnlock()
	return am.currentUser
}

func (am *AuthManager) CurrentOrg() *api.Org {
	am.mu.RLock()
	defer am.mu.RUnlock()
	return am.currentOrg
}

func (am *AuthManager) Organizations() []api.Org {
	am.mu.RLock()
	defer am.mu.RUnlock()
	return am.organizations
}

func (am *AuthManager) IsInitializing() bool {
	am.mu.RLock()
	defer am.mu.RUnlock()
	return am.isInitializing
}

func (am *AuthManager) ErrorMessage() *string {
	am.mu.RLock()
	defer am.mu.RUnlock()
	return am.errorMessage
}

func (am *AuthManager) DeviceAuthCode() *string {
	am.mu.RLock()
	defer am.mu.RUnlock()
	return am.deviceAuthCode
}

func (am *AuthManager) DeviceAuthLoginURL() *string {
	am.mu.RLock()
	defer am.mu.RUnlock()
	return am.deviceAuthLoginURL
}

func (am *AuthManager) ServerInfo() *api.ServerInfo {
	am.mu.RLock()
	defer am.mu.RUnlock()
	return am.serverInfo
}

func (am *AuthManager) IsServerDown() bool {
	am.mu.RLock()
	defer am.mu.RUnlock()
	return am.isServerDown
}

func (am *AuthManager) SessionExpired() bool {
	am.mu.RLock()
	defer am.mu.RUnlock()
	return am.sessionExpired
}

func (am *AuthManager) IsDeviceAuthInProgress() bool {
	am.mu.RLock()
	defer am.mu.RUnlock()
	return am.isDeviceAuthInProgress
}

func (am *AuthManager) StartDeviceAuthImmediately() bool {
	am.mu.RLock()
	defer am.mu.RUnlock()
	return am.startDeviceAuthImmediately
}

func (am *AuthManager) SetStartDeviceAuthImmediately(v bool) {
	am.mu.Lock()
	defer am.mu.Unlock()
	am.startDeviceAuthImmediately = v
}

func (am *AuthManager) ClearStartDeviceAuthImmediately() {
	am.mu.Lock()
	defer am.mu.Unlock()
	am.startDeviceAuthImmediately = false
}

// ClearDeviceAuth clears the device authentication code and URL
// and ends any sign-in attempt's hold on them: an attempt still running
// can't show its code afterwards.
func (am *AuthManager) ClearDeviceAuth() {
	am.mu.Lock()
	defer am.mu.Unlock()
	am.deviceAuthAttempt++
	am.isDeviceAuthInProgress = false
	am.deviceAuthCode = nil
	am.deviceAuthLoginURL = nil
}

// UpdateCurrentUser updates the current user (used for session verification)
func (am *AuthManager) UpdateCurrentUser(user *api.User) {
	am.mu.Lock()
	defer am.mu.Unlock()
	am.currentUser = user
}

// UpdateCurrentUserFor sets the current user to user, the answer to a
// request made for account userID with baseURL and sessionToken (see
// CurrentSession), only if that is still the current session, checked
// under the same lock. It reports whether it did.
func (am *AuthManager) UpdateCurrentUserFor(userID, baseURL, sessionToken string, user *api.User) bool {
	am.mu.Lock()
	defer am.mu.Unlock()
	if !am.isCurrentLocked(userID, baseURL, sessionToken) {
		return false
	}
	am.currentUser = user
	return true
}

// APIClient returns a reference to the API client
func (am *AuthManager) APIClient() *api.APIClient {
	return am.apiClient
}

// Helper function
func contains(s, substr string) bool {
	return len(s) >= len(substr) && (s == substr ||
		(len(s) > len(substr) && (s[:len(substr)] == substr || s[len(s)-len(substr):] == substr ||
			strings.Contains(s, substr))))
}
