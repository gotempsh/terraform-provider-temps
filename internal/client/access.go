// SPDX-FileCopyrightText: 2024-2026 Temps Contributors
// SPDX-License-Identifier: MIT OR Apache-2.0

package client

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// IPAccessCIDR is one entry of an IP access policy.
type IPAccessCIDR struct {
	CIDR        string  `json:"cidr"`
	Description *string `json:"description,omitempty"`
}

// IPAccessPolicy is a project-wide or per-environment IP access policy.
type IPAccessPolicy struct {
	ProjectID     int64          `json:"project_id"`
	EnvironmentID *int64         `json:"environment_id"`
	Configured    bool           `json:"configured"`
	Mode          string         `json:"mode"`
	CIDRs         []IPAccessCIDR `json:"cidrs"`
	Warnings      []string       `json:"warnings"`
	// Revision changes on every save of the policy; 0 when nothing is
	// stored. Servers before 2026-11-28 leave it out.
	Revision *int64 `json:"revision"`
}

// SetIPAccessPolicyRequest replaces an IP access policy.
type SetIPAccessPolicyRequest struct {
	Mode               string         `json:"mode"`
	CIDRs              []IPAccessCIDR `json:"cidrs"`
	AcknowledgeLockout bool           `json:"acknowledge_lockout"`
	// ExpectedRevision makes Temps refuse the save with a 409 when the
	// stored policy is no longer at this revision (saved by someone else in
	// between). Older servers ignore it.
	ExpectedRevision *int64 `json:"expected_revision,omitempty"`
}

// IsStaleRevision reports whether err is Temps refusing a save because the
// policy changed since expected_revision was read.
func IsStaleRevision(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusConflict &&
		(apiErr.Title == "Policy Changed Since Read" || strings.Contains(apiErr.Detail, "was saved again since it was read"))
}

func ipAccessPath(projectID, envID int64) string {
	if envID == 0 {
		return idPath("/projects/%d/ip-access", projectID)
	}
	return idPath("/projects/%d/environments/%d/ip-access", projectID, envID)
}

// GetIPAccessPolicy reads the project policy (envID 0) or an environment's.
func (c *Client) GetIPAccessPolicy(ctx context.Context, projectID, envID int64) (*IPAccessPolicy, error) {
	var p IPAccessPolicy
	return &p, c.do(ctx, http.MethodGet, ipAccessPath(projectID, envID), nil, nil, &p)
}

// SetIPAccessPolicy replaces the project policy (envID 0) or an environment's.
func (c *Client) SetIPAccessPolicy(ctx context.Context, projectID, envID int64, req SetIPAccessPolicyRequest) (*IPAccessPolicy, error) {
	if req.CIDRs == nil {
		req.CIDRs = []IPAccessCIDR{}
	}
	var p IPAccessPolicy
	return &p, c.do(ctx, http.MethodPut, ipAccessPath(projectID, envID), nil, req, &p)
}

// DeleteIPAccessPolicy removes a stored policy; an environment then inherits
// the project policy.
func (c *Client) DeleteIPAccessPolicy(ctx context.Context, projectID, envID int64) error {
	return c.do(ctx, http.MethodDelete, ipAccessPath(projectID, envID), nil, nil, nil)
}

// DeploymentToken is a project token used by deployed apps and CI.
type DeploymentToken struct {
	ID            int64     `json:"id"`
	ProjectID     int64     `json:"project_id"`
	EnvironmentID *int64    `json:"environment_id"`
	Name          string    `json:"name"`
	TokenPrefix   string    `json:"token_prefix"`
	Permissions   *[]string `json:"permissions"`
	IsActive      *bool     `json:"is_active"`
	ExpiresAt     *string   `json:"expires_at"`
	// Token is only returned when the token is created.
	Token string `json:"token,omitempty"`
}

// CreateDeploymentTokenRequest is the body of POST /projects/{id}/deployment-tokens.
type CreateDeploymentTokenRequest struct {
	Name          string    `json:"name"`
	EnvironmentID *int64    `json:"environment_id,omitempty"`
	ExpiresAt     *string   `json:"expires_at,omitempty"`
	Permissions   *[]string `json:"permissions,omitempty"`
}

// UpdateDeploymentTokenRequest is the body of PATCH .../deployment-tokens/{id}.
type UpdateDeploymentTokenRequest struct {
	Name        *string   `json:"name,omitempty"`
	IsActive    *bool     `json:"is_active,omitempty"`
	ExpiresAt   *string   `json:"expires_at,omitempty"`
	Permissions *[]string `json:"permissions,omitempty"`
}

// CreateDeploymentToken mints a deployment token; the response carries the
// only copy of the token value.
func (c *Client) CreateDeploymentToken(ctx context.Context, projectID int64, req CreateDeploymentTokenRequest) (*DeploymentToken, error) {
	var t DeploymentToken
	return &t, c.do(ctx, http.MethodPost, idPath("/projects/%d/deployment-tokens", projectID), nil, req, &t)
}

// GetDeploymentToken reads a deployment token (without its value).
func (c *Client) GetDeploymentToken(ctx context.Context, projectID, id int64) (*DeploymentToken, error) {
	var t DeploymentToken
	return &t, c.do(ctx, http.MethodGet, idPath("/projects/%d/deployment-tokens/%d", projectID, id), nil, nil, &t)
}

// UpdateDeploymentToken partially updates a deployment token.
func (c *Client) UpdateDeploymentToken(ctx context.Context, projectID, id int64, req UpdateDeploymentTokenRequest) (*DeploymentToken, error) {
	var t DeploymentToken
	return &t, c.do(ctx, http.MethodPatch, idPath("/projects/%d/deployment-tokens/%d", projectID, id), nil, req, &t)
}

// DeleteDeploymentToken revokes a deployment token.
func (c *Client) DeleteDeploymentToken(ctx context.Context, projectID, id int64) error {
	return c.do(ctx, http.MethodDelete, idPath("/projects/%d/deployment-tokens/%d", projectID, id), nil, nil, nil)
}

// Team groups users for project access.
type Team struct {
	ID          int64   `json:"id"`
	Name        string  `json:"name"`
	Slug        string  `json:"slug"`
	Description *string `json:"description"`
}

// TeamRequest creates a team, or updates one (nil fields unchanged; the slug
// cannot change).
type TeamRequest struct {
	Name        *string `json:"name,omitempty"`
	Slug        *string `json:"slug,omitempty"`
	Description *string `json:"description,omitempty"`
}

// CreateTeam creates a team.
func (c *Client) CreateTeam(ctx context.Context, req TeamRequest) (*Team, error) {
	var t Team
	return &t, c.do(ctx, http.MethodPost, "/teams", nil, req, &t)
}

// GetTeam reads a team.
func (c *Client) GetTeam(ctx context.Context, id int64) (*Team, error) {
	var t Team
	return &t, c.do(ctx, http.MethodGet, idPath("/teams/%d", id), nil, nil, &t)
}

// UpdateTeam partially updates a team.
func (c *Client) UpdateTeam(ctx context.Context, id int64, req TeamRequest) (*Team, error) {
	var t Team
	return &t, c.do(ctx, http.MethodPatch, idPath("/teams/%d", id), nil, req, &t)
}

// DeleteTeam deletes a team and its project grants.
func (c *Client) DeleteTeam(ctx context.Context, id int64) error {
	return c.do(ctx, http.MethodDelete, idPath("/teams/%d", id), nil, nil, nil)
}

// ProjectAccess grants a team a role on a project.
type ProjectAccess struct {
	ID        int64  `json:"id"`
	ProjectID int64  `json:"project_id"`
	TeamID    int64  `json:"team_id"`
	Role      string `json:"role"`
}

// ListProjectAccess lists a project's team grants.
func (c *Client) ListProjectAccess(ctx context.Context, projectID int64) ([]ProjectAccess, error) {
	var out []ProjectAccess
	return out, c.do(ctx, http.MethodGet, idPath("/projects/%d/access", projectID), nil, nil, &out)
}

// GetProjectAccess reads one team's grant on a project, with
// GET /projects/{id}/access/{team_id} (Temps from 2026-11-28 on). Older
// servers have no such route, so the list is filtered there. A missing grant
// is a 404 APIError either way.
func (c *Client) GetProjectAccess(ctx context.Context, projectID, teamID int64) (*ProjectAccess, error) {
	var a ProjectAccess
	err := c.do(ctx, http.MethodGet, idPath("/projects/%d/access/%d", projectID, teamID), nil, nil, &a)
	if !IsUnsupported(err) {
		if err != nil {
			return nil, err
		}
		return &a, nil
	}
	all, err := c.ListProjectAccess(ctx, projectID)
	if err != nil {
		return nil, err
	}
	for i := range all {
		if all[i].TeamID == teamID {
			return &all[i], nil
		}
	}
	return nil, notFoundError(idPath("/projects/%d/access", projectID), fmt.Sprintf("project %d has no access grant for team %d", projectID, teamID))
}

// GrantProjectAccess grants a team a role on a project. Temps from
// 2026-11-28 on refuses a second grant for the same team with a 409; earlier
// releases upsert, replacing the role.
func (c *Client) GrantProjectAccess(ctx context.Context, projectID, teamID int64, role string) (*ProjectAccess, error) {
	var a ProjectAccess
	body := map[string]any{"team_id": teamID, "role": role}
	return &a, c.do(ctx, http.MethodPost, idPath("/projects/%d/access", projectID), nil, body, &a)
}

// UpdateProjectAccessRole changes the role of an existing grant, with
// PATCH /projects/{id}/access/{team_id} (Temps from 2026-11-28 on). Older
// servers have no such route: IsUnsupported reports it, and a second
// GrantProjectAccess changes the role there instead.
func (c *Client) UpdateProjectAccessRole(ctx context.Context, projectID, teamID int64, role string) (*ProjectAccess, error) {
	var a ProjectAccess
	body := map[string]any{"role": role}
	return &a, c.do(ctx, http.MethodPatch, idPath("/projects/%d/access/%d", projectID, teamID), nil, body, &a)
}

// RevokeProjectAccess removes a team's grant on a project.
func (c *Client) RevokeProjectAccess(ctx context.Context, projectID, teamID int64) error {
	return c.do(ctx, http.MethodDelete, idPath("/projects/%d/access/%d", projectID, teamID), nil, nil, nil)
}

// APIKey is a Temps API key. Its value is returned only when it is created.
type APIKey struct {
	ID            int64     `json:"id"`
	Name          string    `json:"name"`
	KeyPrefix     string    `json:"key_prefix"`
	RoleType      string    `json:"role_type"`
	Permissions   *[]string `json:"permissions"`
	ProjectID     *int64    `json:"project_id"`
	EnvironmentID *int64    `json:"environment_id"`
	IsActive      *bool     `json:"is_active"`
	ExpiresAt     *string   `json:"expires_at"`
	// APIKey is only returned when the key is created.
	APIKey string `json:"api_key,omitempty"`
}

// CreateAPIKeyRequest is the body of POST /api-keys. Without expires_at
// Temps sets an expiry one year ahead.
type CreateAPIKeyRequest struct {
	Name          string    `json:"name"`
	RoleType      string    `json:"role_type"`
	Permissions   *[]string `json:"permissions,omitempty"`
	ProjectID     *int64    `json:"project_id,omitempty"`
	EnvironmentID *int64    `json:"environment_id,omitempty"`
	ExpiresAt     *string   `json:"expires_at,omitempty"`
}

// UpdateAPIKeyRequest is the body of PATCH /api-keys/{id}. Temps ignores
// permissions on update, so the client does not send them.
type UpdateAPIKeyRequest struct {
	Name      *string `json:"name,omitempty"`
	IsActive  *bool   `json:"is_active,omitempty"`
	ExpiresAt *string `json:"expires_at,omitempty"`
}

// CreateAPIKey mints an API key; the response carries the key value once.
func (c *Client) CreateAPIKey(ctx context.Context, req CreateAPIKeyRequest) (*APIKey, error) {
	var k APIKey
	return &k, c.do(ctx, http.MethodPost, "/api-keys", nil, req, &k)
}

// GetAPIKey reads an API key (without its value).
func (c *Client) GetAPIKey(ctx context.Context, id int64) (*APIKey, error) {
	var k APIKey
	return &k, c.do(ctx, http.MethodGet, idPath("/api-keys/%d", id), nil, nil, &k)
}

// UpdateAPIKey partially updates an API key.
func (c *Client) UpdateAPIKey(ctx context.Context, id int64, req UpdateAPIKeyRequest) (*APIKey, error) {
	var k APIKey
	return &k, c.do(ctx, http.MethodPatch, idPath("/api-keys/%d", id), nil, req, &k)
}

// DeleteAPIKey revokes an API key.
func (c *Client) DeleteAPIKey(ctx context.Context, id int64) error {
	return c.do(ctx, http.MethodDelete, idPath("/api-keys/%d", id), nil, nil, nil)
}
