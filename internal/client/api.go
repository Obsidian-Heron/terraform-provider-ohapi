package client

import (
	"context"
	"errors"
	"net/url"
	"strconv"
)

// The typed endpoint helpers. Field names mirror the JSON the server sends (src/lib/api/*).

type Organization struct {
	ID                             string `json:"id"`
	Name                           string `json:"name"`
	Slug                           string `json:"slug"`
	Role                           string `json:"role"`
	RequireDualControlOnProduction bool   `json:"requireDualControlOnProduction"`
	ProductionApprovalQuorum       int64  `json:"productionApprovalQuorum"`
}

type EnvironmentRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type Project struct {
	ID             string           `json:"id"`
	Name           string           `json:"name"`
	Slug           string           `json:"slug"`
	OrganizationID string           `json:"organizationId"`
	Role           string           `json:"role"`
	Environments   []EnvironmentRef `json:"environments"`
	CreatedAt      string           `json:"createdAt"`
}

type Environment struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	ProjectID string `json:"projectId"`
}

// SecretMeta is the metadata read: no value, and no audit row.
type SecretMeta struct {
	ID            string  `json:"id"`
	Key           string  `json:"key"`
	Version       int64   `json:"version"`
	ValueType     string  `json:"valueType"`
	FormatRegex   *string `json:"formatRegex"`
	RotationDueAt *string `json:"rotationDueAt"`
	ExpiresAt     *string `json:"expiresAt"`
	IsReference   bool    `json:"isReference"`
	UpdatedAt     string  `json:"updatedAt"`
}

// SecretWrite is the PUT/POST body. Pointer fields marshal as an explicit null when nil, which
// clears the column: config is authoritative.
type SecretWrite struct {
	Key           string  `json:"key,omitempty"`
	Value         string  `json:"value"`
	ValueType     string  `json:"valueType,omitempty"`
	FormatRegex   *string `json:"formatRegex"`
	RotationDueAt *string `json:"rotationDueAt"`
	ExpiresAt     *string `json:"expiresAt"`
	Note          *string `json:"note"`
}

// SecretPatch is the metadata-only body. All three are always present (null clears).
type SecretPatch struct {
	FormatRegex   *string `json:"formatRegex"`
	RotationDueAt *string `json:"rotationDueAt"`
	ExpiresAt     *string `json:"expiresAt"`
	Note          *string `json:"note"`
}

type WriteResult struct {
	Key     string `json:"key"`
	ID      string `json:"id"`
	Version int64  `json:"version"`
	Created bool   `json:"created"`
}

type SecretValue struct {
	Key         string  `json:"key"`
	Value       string  `json:"value"`
	IsReference bool    `json:"isReference"`
	Resolved    bool    `json:"resolved"`
	ValueType   string  `json:"valueType"`
	ExpiresAt   *string `json:"expiresAt"`
}

type ChangeRequest struct {
	ID                string  `json:"id"`
	Status            string  `json:"status"`
	Action            string  `json:"action"`
	SecretKey         string  `json:"secretKey"`
	EnvironmentName   string  `json:"environmentName"`
	ProjectID         string  `json:"projectId"`
	RequiredApprovals int64   `json:"requiredApprovals"`
	Approvals         int64   `json:"approvals"`
	Note              *string `json:"note"`
}

func get(ctx context.Context, c *Client, out any, segments ...string) error {
	p, err := Path(segments...)
	if err != nil {
		return err
	}
	return c.Do(ctx, "GET", p, nil, nil, out)
}

// maxOrganizationPages bounds the walk at 500 organizations per page.
const maxOrganizationPages = 100

// ListOrganizations walks every page. It stops at page >= totalPages, never on a short page.
func (c *Client) ListOrganizations(ctx context.Context) ([]Organization, error) {
	var all []Organization
	for page := 1; ; page++ {
		var env struct {
			Data       []Organization `json:"data"`
			Page       int            `json:"page"`
			TotalPages int            `json:"totalPages"`
		}
		q := url.Values{"page": {strconv.Itoa(page)}, "pageSize": {"500"}}
		if err := c.Do(ctx, "GET", "/api/v1/organizations?"+q.Encode(), nil, nil, &env); err != nil {
			return nil, err
		}
		all = append(all, env.Data...)
		if page >= env.TotalPages {
			return all, nil
		}
		// A partial list would be taken for the whole one. api_url is user-chosen, so bound the walk.
		if page >= maxOrganizationPages {
			return nil, errors.New("the organization list is longer than the page limit")
		}
	}
}

func (c *Client) GetOrganization(ctx context.Context, id string) (*Organization, error) {
	var out Organization
	if err := get(ctx, c, &out, "organizations", id); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) GetProject(ctx context.Context, id string) (*Project, error) {
	var out Project
	if err := get(ctx, c, &out, "projects", id); err != nil {
		return nil, err
	}
	return &out, nil
}

// FindProject filters the frozen, unpaginated GET /projects by organization id and slug.
func (c *Client) FindProject(ctx context.Context, organizationID, slug string) (*Project, error) {
	var out struct {
		Projects []struct {
			Project
			Organization struct {
				ID string `json:"id"`
			} `json:"organization"`
		} `json:"projects"`
	}
	if err := get(ctx, c, &out, "projects"); err != nil {
		return nil, err
	}
	for _, p := range out.Projects {
		if p.Organization.ID == organizationID && p.Slug == slug {
			project := p.Project
			project.OrganizationID = p.Organization.ID
			return &project, nil
		}
	}
	return nil, &APIError{Status: 404, Message: "Project not found"}
}

func (c *Client) CreateProject(ctx context.Context, organizationID, name, slug string) (*Project, error) {
	var out Project
	body := map[string]string{"organizationId": organizationID, "name": name, "slug": slug}
	if err := c.Do(ctx, "POST", "/api/v1/projects", nil, body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) UpdateProject(ctx context.Context, id, name, slug string) error {
	p, err := Path("projects", id)
	if err != nil {
		return err
	}
	return c.Do(ctx, "PATCH", p, nil, map[string]string{"name": name, "slug": slug}, nil)
}

func (c *Client) DeleteProject(ctx context.Context, id, slug string) error {
	p, err := Path("projects", id)
	if err != nil {
		return err
	}
	return c.Do(ctx, "DELETE", p, map[string]string{"x-confirm-destroy": slug}, nil, nil)
}

func (c *Client) CreateEnvironment(ctx context.Context, projectID, name string) (*Environment, error) {
	p, err := Path("projects", projectID, "environments")
	if err != nil {
		return nil, err
	}
	var out Environment
	if err := c.Do(ctx, "POST", p, nil, map[string]string{"name": name}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) GetEnvironment(ctx context.Context, projectID, name string) (*Environment, error) {
	var out Environment
	if err := get(ctx, c, &out, "projects", projectID, "environments", name); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) DeleteEnvironment(ctx context.Context, projectID, name string) error {
	p, err := Path("projects", projectID, "environments", name)
	if err != nil {
		return err
	}
	return c.Do(ctx, "DELETE", p, map[string]string{"x-confirm-destroy": name}, nil, nil)
}

func secretPath(projectID, env, key string, tail ...string) (string, error) {
	segs := append([]string{"projects", projectID, "environments", env, "secrets", key}, tail...)
	return Path(segs...)
}

func confirmHeader(confirmProduction bool) map[string]string {
	if confirmProduction {
		return map[string]string{"x-confirm-production": "true"}
	}
	return nil
}

func (c *Client) GetSecret(ctx context.Context, projectID, env, key string) (*SecretMeta, error) {
	var out SecretMeta
	if err := get(ctx, c, &out, "projects", projectID, "environments", env, "secrets", key); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetSecretValue is the audited read: it writes one READ row naming the key.
func (c *Client) GetSecretValue(ctx context.Context, projectID, env, key string) (*SecretValue, error) {
	var out SecretValue
	if err := get(ctx, c, &out, "projects", projectID, "environments", env, "secrets", key, "value"); err != nil {
		return nil, err
	}
	return &out, nil
}

// CreateSecret is POST: create-only, 409 if the key exists.
func (c *Client) CreateSecret(ctx context.Context, projectID, env, key string, body SecretWrite, confirmProduction bool) (*WriteResult, error) {
	p, err := Path("projects", projectID, "environments", env, "secrets")
	if err != nil {
		return nil, err
	}
	body.Key = key
	var out WriteResult
	if err := c.Do(ctx, "POST", p, confirmHeader(confirmProduction), body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// PutSecret is the upsert; replaying it converges.
func (c *Client) PutSecret(ctx context.Context, projectID, env, key string, body SecretWrite, confirmProduction bool) (*WriteResult, error) {
	p, err := secretPath(projectID, env, key)
	if err != nil {
		return nil, err
	}
	body.Key = ""
	var out WriteResult
	if err := c.Do(ctx, "PUT", p, confirmHeader(confirmProduction), body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) PatchSecret(ctx context.Context, projectID, env, key string, body SecretPatch, confirmProduction bool) error {
	p, err := secretPath(projectID, env, key)
	if err != nil {
		return err
	}
	return c.Do(ctx, "PATCH", p, confirmHeader(confirmProduction), body, nil)
}

func (c *Client) DeleteSecret(ctx context.Context, projectID, env, key string, confirmProduction bool) error {
	p, err := secretPath(projectID, env, key)
	if err != nil {
		return err
	}
	return c.Do(ctx, "DELETE", p, confirmHeader(confirmProduction), nil, nil)
}

func (c *Client) GetChangeRequest(ctx context.Context, id string) (*ChangeRequest, error) {
	var out ChangeRequest
	if err := get(ctx, c, &out, "change-requests", id); err != nil {
		return nil, err
	}
	return &out, nil
}
