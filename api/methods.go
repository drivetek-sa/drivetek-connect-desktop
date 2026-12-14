package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/t1nk333r/drivetek-connect-desktop/config"
	"github.com/t1nk333r/drivetek-connect-desktop/version"
)

// Login authenticates a user with email and password
func (c *APIClient) Login(email, password string, code *string) (*LoginResponse, string, error) {
	requestBody := LoginRequest{
		Email:    email,
		Password: password,
		Code:     code,
	}

	bodyData, err := json.Marshal(requestBody)
	if err != nil {
		return nil, "", &APIError{Type: ErrorTypeDecodingError, Err: err}
	}

	data, resp, err := c.makeRequest("POST", "/auth/login", bodyData)
	if err != nil {
		return nil, "", err
	}

	var loginResponse LoginResponse
	if err := c.parseResponse(data, resp, &loginResponse); err != nil {
		return nil, "", err
	}

	// Extract session token from cookie
	sessionToken := extractCookie(resp, c.sessionCookieName)
	if sessionToken == "" {
		sessionToken = extractCookie(resp, "p_session")
	}

	if sessionToken == "" {
		return nil, "", &APIError{Type: ErrorTypeInvalidResponse, Message: "No session token in response"}
	}

	return &loginResponse, sessionToken, nil
}

// deviceCodePattern is what a device sign-in code may look like. Pangolin
// sends 8 characters from A-Z and 2-9 split by a dash ("ABCD-EF23"); anything
// else (a NUL, '/', '?', '&') is refused before it goes into a URL or to the
// browser.
var deviceCodePattern = regexp.MustCompile(`^[A-Za-z0-9-]{4,32}$`)

// ValidDeviceCode reports whether code looks like a device sign-in code.
func ValidDeviceCode(code string) bool {
	return deviceCodePattern.MatchString(code)
}

// StartDeviceAuth starts a device authentication flow. Canceling ctx cancels
// the request.
func (c *APIClient) StartDeviceAuth(ctx context.Context, applicationName string, deviceName *string) (*DeviceAuthStartResponse, error) {
	requestBody := DeviceAuthStartRequest{
		ApplicationName: applicationName,
		DeviceName:      deviceName,
	}

	bodyData, err := json.Marshal(requestBody)
	if err != nil {
		return nil, &APIError{Type: ErrorTypeDecodingError, Err: err}
	}

	data, resp, err := c.makeRequestCtx(ctx, c.endpoint(), "POST", "/auth/device-web-auth/start", bodyData)
	if err != nil {
		return nil, err
	}

	var response DeviceAuthStartResponse
	if err := c.parseResponse(data, resp, &response); err != nil {
		return nil, err
	}
	if !ValidDeviceCode(response.Code) {
		return nil, &APIError{Type: ErrorTypeInvalidResponse, Message: "The server sent an invalid sign-in code"}
	}

	return &response, nil
}

// PollDeviceAuth polls for device authentication status. Canceling ctx
// cancels the request.
func (c *APIClient) PollDeviceAuth(ctx context.Context, code string) (*DeviceAuthPollResponse, *string, error) {
	if !ValidDeviceCode(code) {
		return nil, nil, &APIError{Type: ErrorTypeInvalidURL, Message: "Invalid sign-in code"}
	}
	path := devicePollPath + url.PathEscape(code)
	data, resp, err := c.makeRequestCtx(ctx, c.endpoint(), "GET", path, nil)
	if err != nil {
		return nil, nil, err
	}

	var pollResponse DeviceAuthPollResponse
	if err := c.parseResponse(data, resp, &pollResponse); err != nil {
		return nil, nil, err
	}
	// The server puts the code's state ("Code not yet verified", "Code
	// expired", "Code not found") in the wrapper's message, not in data.
	if pollResponse.Message == nil {
		var wrapper APIResponse[json.RawMessage]
		if json.Unmarshal(data, &wrapper) == nil && wrapper.Message != "" {
			message := wrapper.Message
			pollResponse.Message = &message
		}
	}

	// Extract token if verified
	var sessionToken *string
	if pollResponse.Verified && pollResponse.Token != nil {
		sessionToken = pollResponse.Token
	} else {
		// Also try to extract from cookie
		token := extractCookie(resp, c.sessionCookieName)
		if token != "" {
			sessionToken = &token
		}
	}

	return &pollResponse, sessionToken, nil
}

// Logout logs out the current user
func (c *APIClient) Logout() error {
	data, resp, err := c.makeRequest("POST", "/auth/logout", []byte("{}"))
	if err != nil {
		return err
	}

	var emptyResponse EmptyResponse
	return c.parseResponse(data, resp, &emptyResponse)
}

// GetUser gets the current user information
func (c *APIClient) GetUser() (*User, error) {
	data, resp, err := c.makeRequest("GET", "/user", nil)
	if err != nil {
		return nil, err
	}

	var user User
	if err := c.parseResponse(data, resp, &user); err != nil {
		return nil, err
	}

	return &user, nil
}

// RecoverOlmFromFingerprint recovers a user's OLM credentials from
// a fingerprint.
func (c *APIClient) RecoverOlmFromFingerprint(userID string, platformFingerprint string) (*RecoverOlmResponse, error) {
	path := fmt.Sprintf("/user/%s/olm/recover", userID)
	requestBody := RecoverOlmRequest{
		PlatformFingerprint: platformFingerprint,
	}
	bodyData, err := json.Marshal(requestBody)
	if err != nil {
		return nil, &APIError{Type: ErrorTypeDecodingError, Err: err}
	}

	data, resp, err := c.makeRequest("POST", path, bodyData)
	if err != nil {
		return nil, err
	}

	var newOlmCreds RecoverOlmResponse
	if err := c.parseResponse(data, resp, &newOlmCreds); err != nil {
		return nil, err
	}

	return &newOlmCreds, nil
}

// ListUserOrgs lists organizations for a user
func (c *APIClient) ListUserOrgs(userId string) (*ListUserOrgsResponse, error) {
	path := fmt.Sprintf("/user/%s/orgs", userId)
	data, resp, err := c.makeRequest("GET", path, nil)
	if err != nil {
		return nil, err
	}

	var response ListUserOrgsResponse
	if err := c.parseResponse(data, resp, &response); err != nil {
		return nil, err
	}

	return &response, nil
}

// CreateOlm creates an OLM for a user
func (c *APIClient) CreateOlm(userId, name string) (*CreateOlmResponse, error) {
	requestBody := CreateOlmRequest{
		Name: name,
	}

	bodyData, err := json.Marshal(requestBody)
	if err != nil {
		return nil, &APIError{Type: ErrorTypeDecodingError, Err: err}
	}

	path := fmt.Sprintf("/user/%s/olm", userId)
	data, resp, err := c.makeRequest("PUT", path, bodyData)
	if err != nil {
		return nil, err
	}

	var response CreateOlmResponse
	if err := c.parseResponse(data, resp, &response); err != nil {
		return nil, err
	}

	return &response, nil
}

// GetUserOlm gets an OLM for a user by userId and olmId
// orgId is optional and will be included as a query parameter if provided
func (c *APIClient) GetUserOlm(userId, olmId string, orgId *string) (*Olm, error) {
	path := fmt.Sprintf("/user/%s/olm/%s", userId, olmId)

	// Build query parameters if orgId is provided
	if orgId != nil && *orgId != "" {
		params := url.Values{}
		params.Set("orgId", *orgId)
		path = fmt.Sprintf("%s?%s", path, params.Encode())
	}

	data, resp, err := c.makeRequest("GET", path, nil)
	if err != nil {
		return nil, err
	}

	var olm Olm
	if err := c.parseResponse(data, resp, &olm); err != nil {
		return nil, err
	}

	return &olm, nil
}

// GetOrg gets an organization by ID
func (c *APIClient) GetOrg(orgId string) (*GetOrgResponse, error) {
	path := fmt.Sprintf("/org/%s", orgId)
	data, resp, err := c.makeRequest("GET", path, nil)
	if err != nil {
		return nil, err
	}

	var response GetOrgResponse
	if err := c.parseResponse(data, resp, &response); err != nil {
		return nil, err
	}

	return &response, nil
}

// CheckOrgUserAccess checks if a user has access to an organization
func (c *APIClient) CheckOrgUserAccess(orgId, userId string) (*CheckOrgUserAccessResponse, error) {
	path := fmt.Sprintf("/org/%s/user/%s/check", orgId, userId)
	data, resp, err := c.makeRequest("GET", path, nil)
	if err != nil {
		return nil, err
	}

	var response CheckOrgUserAccessResponse
	if err := c.parseResponse(data, resp, &response); err != nil {
		return nil, err
	}

	return &response, nil
}

// GetClient gets a client by ID
func (c *APIClient) GetClient(clientId int) (*GetClientResponse, error) {
	path := fmt.Sprintf("/client/%d", clientId)
	data, resp, err := c.makeRequest("GET", path, nil)
	if err != nil {
		return nil, err
	}

	var response GetClientResponse
	if err := c.parseResponse(data, resp, &response); err != nil {
		return nil, err
	}

	return &response, nil
}

// GetMyDevice gets the current device information including user, organizations, and OLM
func (c *APIClient) GetMyDevice(olmId string) (*MyDeviceResponse, error) {
	// Build query parameters
	params := url.Values{}
	params.Set("olmId", olmId)
	path := fmt.Sprintf("/my-device?%s", params.Encode())

	data, resp, err := c.makeRequest("GET", path, nil)
	if err != nil {
		return nil, err
	}

	var response MyDeviceResponse
	if err := c.parseResponse(data, resp, &response); err != nil {
		return nil, err
	}

	return &response, nil
}

// TestConnection tests the connection to the API server
func (c *APIClient) TestConnection() (bool, error) {
	// Create a temporary client with shorter timeout for connection test
	testClient := &http.Client{
		Timeout: 10 * time.Second,
	}

	// Use HEAD request to test connection
	fullURL := c.CurrentBaseURL()
	req, err := http.NewRequest("HEAD", fullURL, nil)
	if err != nil {
		return false, &APIError{Type: ErrorTypeInvalidURL, Err: err}
	}

	req.Header.Set("User-Agent", version.UserAgent())

	resp, err := testClient.Do(req)
	if err != nil {
		return false, nil // Return false (not an error) if connection fails
	}
	defer resp.Body.Close()

	// Consider 200-299 and 404 as successful connection
	return (resp.StatusCode >= 200 && resp.StatusCode < 300) || resp.StatusCode == 404, nil
}

// GetServerInfo gets server information including version, build type, and license status
func (c *APIClient) GetServerInfo() (*ServerInfo, error) {
	data, resp, err := c.makeRequest("GET", "/server-info", nil)
	if err != nil {
		return nil, err
	}

	var serverInfo ServerInfo
	if err := c.parseResponse(data, resp, &serverInfo); err != nil {
		return nil, err
	}

	return &serverInfo, nil
}

// CheckHealth checks if the server is reachable and responding
// Returns true if status is 200-299, 401, or 403 (server is up)
// Returns false if server is unreachable or returns other error status
func (c *APIClient) CheckHealth() (bool, error) {
	_, resp, err := c.makeRequest("GET", "", nil)
	if err != nil {
		// A redirect means something answered; the requests that follow
		// fail with the redirect error, which says more than "down".
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.Status >= 300 && apiErr.Status < 400 {
			return true, nil
		}
		// Network error means server is down
		return false, nil
	}

	// Server is up if status is 200-299, 401, or 403
	statusCode := resp.StatusCode
	if (statusCode >= 200 && statusCode < 300) || statusCode == 401 || statusCode == 403 {
		return true, nil
	}

	// Other status codes mean server is down or error
	return false, nil
}

// GetMyClientSettings returns the settings the org manages for the current
// user, or nil if it manages none. Servers that predate client settings answer
// 404, which means the same thing.
func (c *APIClient) GetMyClientSettings(orgID string) (*config.ClientSettings, error) {
	path := fmt.Sprintf("/org/%s/my-client-settings", url.PathEscape(orgID))

	data, resp, err := c.makeRequest("GET", path, nil)
	if err != nil {
		return nil, err
	}

	var response MyClientSettingsResponse
	if err := c.parseResponse(data, resp, &response); err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
			return nil, nil
		}
		return nil, err
	}

	return response.Settings, nil
}

// ListGatewayResources returns every gateway-mode site resource in the org
// (with the IDs of the sites backing each one), fetching all pages. Gateway
// resources are what the client calls exit nodes.
func (c *APIClient) ListGatewayResources(orgID string) ([]SiteResource, error) {
	const pageSize = 100

	var gateways []SiteResource
	for page := 1; ; page++ {
		params := url.Values{}
		params.Set("mode", "gateway")
		params.Set("page", strconv.Itoa(page))
		params.Set("pageSize", strconv.Itoa(pageSize))
		path := fmt.Sprintf("/org/%s/site-resources?%s", url.PathEscape(orgID), params.Encode())

		data, resp, err := c.makeRequest("GET", path, nil)
		if err != nil {
			return nil, err
		}

		var response ListSiteResourcesResponse
		if err := c.parseResponse(data, resp, &response); err != nil {
			return nil, err
		}

		// Servers that predate gateway mode ignore the unknown filter value and
		// return every resource, so filter again here.
		for _, r := range response.SiteResources {
			if r.Mode == "gateway" {
				gateways = append(gateways, r)
			}
		}

		if len(response.SiteResources) < pageSize {
			break
		}
	}

	return gateways, nil
}

// ListLauncherPrivateResources returns one page of the private resources the
// user can reach in orgID, searched and sorted by name on the server.
//
// Servers that predate the `resourceType` filter reject it as an unknown
// parameter (400). Those get the unfiltered list, with public resources dropped
// here, so a page may hold fewer than pageSize items while the pagination still
// counts every resource.
func (c *APIClient) ListLauncherPrivateResources(orgID, query string, page, pageSize int) (*ListLauncherResourcesResponse, error) {
	params := url.Values{}
	params.Set("groupBy", "none")
	params.Set("groupKey", "__all__")
	params.Set("sort_by", "name")
	params.Set("order", "asc")
	params.Set("page", strconv.Itoa(page))
	params.Set("pageSize", strconv.Itoa(pageSize))
	if q := strings.TrimSpace(query); q != "" {
		params.Set("query", q)
	}
	path := fmt.Sprintf("/org/%s/launcher/resources", url.PathEscape(orgID))

	// One endpoint for every request here, so the filter fallback is
	// remembered for the server that answered.
	ep := c.endpoint()
	fetch := func(p url.Values) (*ListLauncherResourcesResponse, error) {
		data, resp, err := c.makeRequestTo(ep, "GET", path+"?"+p.Encode(), nil)
		if err != nil {
			return nil, err
		}
		var result ListLauncherResourcesResponse
		if err := c.parseResponse(data, resp, &result); err != nil {
			return nil, err
		}
		return &result, nil
	}

	server := ep.baseURL
	c.launcherMu.Lock()
	noFilter := c.launcherNoTypeFilter[server]
	c.launcherMu.Unlock()

	var result *ListLauncherResourcesResponse
	var err error
	if noFilter {
		result, err = fetch(params)
	} else {
		filtered := url.Values{}
		for k, v := range params {
			filtered[k] = v
		}
		filtered.Set("resourceType", "site")
		result, err = fetch(filtered)
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.Status == 400 {
			result, err = fetch(params)
			if err == nil {
				c.launcherMu.Lock()
				if c.launcherNoTypeFilter == nil {
					c.launcherNoTypeFilter = map[string]bool{}
				}
				c.launcherNoTypeFilter[server] = true
				c.launcherMu.Unlock()
			}
		}
	}
	if err != nil {
		return nil, err
	}

	private := result.Resources[:0]
	for _, r := range result.Resources {
		if r.IsPrivate() {
			private = append(private, r)
		}
	}
	result.Resources = private
	return result, nil
}

// InvalidateLauncherCache drops the server's cached launcher results for this
// user, so the next list reflects changes made in the last minute.
func (c *APIClient) InvalidateLauncherCache(orgID string) error {
	path := fmt.Sprintf("/org/%s/launcher/invalidate-cache", url.PathEscape(orgID))
	data, resp, err := c.makeRequest("POST", path, []byte("{}"))
	if err != nil {
		return err
	}
	var empty EmptyResponse
	return c.parseResponse(data, resp, &empty)
}
