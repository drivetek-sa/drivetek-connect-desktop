package api

import "github.com/t1nk333r/drivetek-connect-desktop/config"

// APIResponse is the wrapper structure for all API responses
type APIResponse[T any] struct {
	Success *bool  `json:"success,omitempty"`
	Error   *bool  `json:"error,omitempty"`
	Status  int    `json:"status,omitempty"`
	Message string `json:"message,omitempty"`
	Data    T      `json:"data,omitempty"`
}

// EmptyResponse represents an empty API response
type EmptyResponse struct{}

// LoginRequest represents a login request
type LoginRequest struct {
	Email    string  `json:"email"`
	Password string  `json:"password"`
	Code     *string `json:"code,omitempty"`
}

// LoginResponse represents a login response
type LoginResponse struct {
	UserId                    string  `json:"userId"`
	Email                     string  `json:"email"`
	Username                  *string `json:"username,omitempty"`
	Name                      *string `json:"name,omitempty"`
	CodeRequested             *bool   `json:"codeRequested,omitempty"`
	EmailVerificationRequired *bool   `json:"emailVerificationRequired,omitempty"`
}

// DeviceAuthStartRequest represents a device auth start request
type DeviceAuthStartRequest struct {
	ApplicationName string  `json:"applicationName"`
	DeviceName      *string `json:"deviceName,omitempty"`
}

// DeviceAuthStartResponse represents a device auth start response
type DeviceAuthStartResponse struct {
	Code             string `json:"code"`
	ExpiresInSeconds int64  `json:"expiresInSeconds"`
}

// DeviceAuthPollResponse represents a device auth poll response
type DeviceAuthPollResponse struct {
	Verified bool    `json:"verified"`
	Token    *string `json:"token,omitempty"`
	Message  *string `json:"message,omitempty"`
}

// User represents a user
type User struct {
	Id       string  `json:"id"`
	UserId   string  `json:"userId"` // Alias for Id, used in some contexts
	Email    string  `json:"email"`
	Username *string `json:"username,omitempty"`
	Name     *string `json:"name,omitempty"`
}

// ListUserOrgsResponse represents the response for listing user organizations
type ListUserOrgsResponse struct {
	Orgs []Org `json:"orgs"`
}

// Org represents an organization
type Org struct {
	Id   string `json:"orgId"`
	Name string `json:"name"`
}

// CreateOlmRequest represents a request to create an OLM
type CreateOlmRequest struct {
	Name string `json:"name"`
}

// CreateOlmResponse represents a response from creating an OLM
type CreateOlmResponse struct {
	Id     string `json:"id"`
	OlmId  string `json:"olmId"`
	Secret string `json:"secret"`
	Name   string `json:"name"`
}

type RecoverOlmRequest struct {
	PlatformFingerprint string `json:"platformFingerprint"`
}

type RecoverOlmResponse struct {
	OlmID  string `json:"olmId"`
	Secret string `json:"secret"`
}

// GetOrgResponse represents the response for getting an organization
type GetOrgResponse struct {
	Id   string `json:"id"`
	Name string `json:"name"`
}

// CheckOrgUserAccessResponse represents the response for checking org user access
type CheckOrgUserAccessResponse struct {
	Allowed  bool         `json:"allowed"`
	Error    *string      `json:"error,omitempty"`
	Policies *OrgPolicies `json:"policies,omitempty"`
}

// OrgPolicies represents organization policies
type OrgPolicies struct {
	RequiredTwoFactor *bool             `json:"requiredTwoFactor,omitempty"`
	MaxSessionLength  *MaxSessionLength `json:"maxSessionLength,omitempty"`
	PasswordAge       *PasswordAge      `json:"passwordAge,omitempty"`
}

// MaxSessionLength represents max session length policy
type MaxSessionLength struct {
	Compliant             bool    `json:"compliant"`
	MaxSessionLengthHours float32 `json:"maxSessionLengthHours"`
	SessionAgeHours       float32 `json:"sessionAgeHours"`
}

// PasswordAge represents password age policy
type PasswordAge struct {
	Compliant          bool    `json:"compliant"`
	MaxPasswordAgeDays float32 `json:"maxPasswordAgeDays"`
	PasswordAgeDays    float32 `json:"passwordAgeDays"`
}

// GetClientResponse represents the response for getting a client
type GetClientResponse struct {
	Id    int     `json:"id"`
	Name  string  `json:"name"`
	OlmId *string `json:"olmId,omitempty"`
}

// MyDeviceUser represents a user in the my device response
type MyDeviceUser struct {
	UserId           string  `json:"userId"`
	Email            string  `json:"email"`
	Username         *string `json:"username,omitempty"`
	Name             *string `json:"name,omitempty"`
	Type             *string `json:"type,omitempty"`
	TwoFactorEnabled *bool   `json:"twoFactorEnabled,omitempty"`
	EmailVerified    *bool   `json:"emailVerified,omitempty"`
	ServerAdmin      *bool   `json:"serverAdmin,omitempty"`
	IdpName          *string `json:"idpName,omitempty"`
	IdpId            *int    `json:"idpId,omitempty"`
}

// ResponseOrg represents an organization in the my device response
type ResponseOrg struct {
	OrgId   string `json:"orgId"`
	OrgName string `json:"orgName"`
	RoleId  int    `json:"roleId"`
}

// Olm represents an OLM (Online Management) record
type Olm struct {
	OlmId   string  `json:"olmId"`
	UserId  string  `json:"userId"`
	Name    *string `json:"name,omitempty"`
	Secret  *string `json:"secret,omitempty"`
	Blocked *bool   `json:"blocked,omitempty"`
}

// MyDeviceResponse represents the response for getting my device
type MyDeviceResponse struct {
	User MyDeviceUser  `json:"user"`
	Orgs []ResponseOrg `json:"orgs"`
	Olm  *Olm          `json:"olm,omitempty"`
}

// ServerInfo represents server information including version, build type, and license status
type ServerInfo struct {
	Version                string  `json:"version"`
	SupporterStatusValid   bool    `json:"supporterStatusValid"`
	Build                  string  `json:"build"` // "oss", "enterprise", or "saas"
	EnterpriseLicenseValid bool    `json:"enterpriseLicenseValid"`
	EnterpriseLicenseType  *string `json:"enterpriseLicenseType,omitempty"`
}

// SiteResource is the (partial) shape of an entry returned by
// GET /org/:orgId/site-resources. Only the fields the exit node menu needs are modeled.
type SiteResource struct {
	SiteResourceID int    `json:"siteResourceId"`
	NiceID         string `json:"niceId"`
	Name           string `json:"name"`
	Mode           string `json:"mode"`
	Enabled        bool   `json:"enabled"`
	SiteIDs        []int  `json:"siteIds"`
}

// ListSiteResourcesResponse is the inner `data` of GET /org/:orgId/site-resources.
type ListSiteResourcesResponse struct {
	SiteResources []SiteResource `json:"siteResources"`
}

// MyClientSettingsResponse represents the response for getting the settings an
// org manages for the current user
type MyClientSettingsResponse struct {
	Settings *config.ClientSettings `json:"settings"`
}

// LauncherLabel is a label on a launcher resource.
type LauncherLabel struct {
	LabelID int    `json:"labelId"`
	Name    string `json:"name"`
	Color   string `json:"color"`
}

// LauncherSite is a site serving a launcher resource.
type LauncherSite struct {
	SiteID int    `json:"siteId"`
	Name   string `json:"name"`
	NiceID string `json:"niceId"`
	Type   string `json:"type"`
	Online *bool  `json:"online"`
}

// LauncherResource is a resource from GET /org/:orgId/launcher/resources.
// ResourceType is "site" for private resources and "public" for public ones.
type LauncherResource struct {
	Key             string  `json:"launcherResourceKey"`
	ResourceType    string  `json:"resourceType"`
	ResourceID      int     `json:"resourceId"`
	SiteResourceID  *int    `json:"siteResourceId"`
	NiceID          string  `json:"niceId"`
	Name            string  `json:"name"`
	AccessDisplay   string  `json:"accessDisplay"`
	AccessCopyValue string  `json:"accessCopyValue"`
	AccessURL       *string `json:"accessUrl"`
	Enabled         bool    `json:"enabled"`
	Mode            string  `json:"mode"`
	// Alias and PamMode are private resources only, and missing from older servers.
	Alias   *string         `json:"alias"`
	PamMode *string         `json:"pamMode"`
	Labels  []LauncherLabel `json:"labels"`
	Sites   []LauncherSite  `json:"sites"`
}

// IsPrivate reports whether this is a private (site) resource.
func (r LauncherResource) IsPrivate() bool { return r.ResourceType == "site" }

// LauncherPagination is the paging info of a launcher list.
type LauncherPagination struct {
	Total    int `json:"total"`
	Page     int `json:"page"`
	PageSize int `json:"pageSize"`
}

// ListLauncherResourcesResponse is the inner `data` of GET /org/:orgId/launcher/resources.
type ListLauncherResourcesResponse struct {
	Resources  []LauncherResource `json:"resources"`
	Pagination LauncherPagination `json:"pagination"`
}

// HasMore reports whether pages after this one exist.
func (p LauncherPagination) HasMore() bool { return p.Page*p.PageSize < p.Total }

// SignSSHKeyRequest asks the server to sign a public key for an SSH resource
// (POST /org/{orgId}/ssh/sign-key), as `pangolin ssh` does.
type SignSSHKeyRequest struct {
	PublicKey string `json:"publicKey"`
	Resource  string `json:"resource"` // alias or identifier
	Username  string `json:"username,omitempty"`
}

// SignSSHKeyResponse is the signed certificate and where to connect. When the
// server has to push the key to the site first, it returns message IDs to
// poll with GetRoundTripMessage before the key works. Certificate is empty
// for resources with manual authentication.
type SignSSHKeyResponse struct {
	MessageIDs     []int64 `json:"messageIds"`
	MessageID      int64   `json:"messageId"`
	Certificate    string  `json:"certificate"`
	AuthDaemonMode string  `json:"authDaemonMode"`
	Hostname       string  `json:"sshHost"`
	User           string  `json:"sshUsername"`
	ResourceID     int     `json:"resourceId"`
	SiteIDs        []int   `json:"siteIds"`
	SiteID         int     `json:"siteId"`
}

// RoundTripMessage is the state of a message the server sent to a site.
type RoundTripMessage struct {
	MessageID int64   `json:"messageId"`
	Complete  bool    `json:"complete"`
	Error     *string `json:"error,omitempty"`
}
