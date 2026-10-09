package provider

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeOhapi is an in-memory ohapi server: just enough of /api/v1 to drive the provider.
type fakeOhapi struct {
	t   *testing.T
	srv *httptest.Server

	mu       sync.Mutex
	token    string
	seq      int
	projects map[string]*fProject
	secrets  map[string]*fSecret // "project/env/key"
	requests []fakeRequest
	crs      map[string]*fCR

	dualControl     bool     // production writes are queued
	crStatusSeq     []string // statuses GET /change-requests/{id} answers, in order; the last repeats
	crPolls         int
	failValuePath   bool // GET …/value answers 500 and counts
	valueHits       int
	extraMetaWrites int    // bumps applied to the next secret metadata GET (simulates others)
	putError        string // when set, PUT answers 422 with this message
}

type fProject struct {
	ID, OrgID, Name, Slug string
	Envs                  map[string]string // name → id
}

type fSecret struct {
	ID, Key, Env, Project string
	Value, ValueType      string
	FormatRegex           *string
	RotationDueAt         *string
	ExpiresAt             *string
	Version               int64
	Updated               time.Time
}

type fCR struct {
	ID, Status string
	Note       *string
	apply      func()
}

type fakeRequest struct {
	Method, Path string
	Header       http.Header
	Body         string
}

func newFake(t *testing.T) *fakeOhapi {
	f := &fakeOhapi{t: t, token: "tok-fake", projects: map[string]*fProject{}, secrets: map[string]*fSecret{}, crs: map[string]*fCR{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeOhapi) id(prefix string) string {
	f.seq++
	return fmt.Sprintf("c%s%020d", prefix, f.seq)
}

func (f *fakeOhapi) reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("content-type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func (f *fakeOhapi) fail(w http.ResponseWriter, status int, msg string) {
	f.reply(w, status, map[string]string{"error": msg})
}

// addProject seeds a project with the three default environments.
func (f *fakeOhapi) addProject(slug string) *fProject {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.newProject("corg00000000000000000001", slug, slug)
}

func (f *fakeOhapi) newProject(org, name, slug string) *fProject {
	p := &fProject{ID: f.id("p"), OrgID: org, Name: name, Slug: slug, Envs: map[string]string{}}
	for _, e := range []string{"development", "preview", "production"} {
		p.Envs[e] = f.id("e")
	}
	f.projects[p.ID] = p
	return p
}

func (f *fakeOhapi) put(p *fProject, env, key, value string) *fSecret {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.store(p.ID, env, key, value)
}

func (f *fakeOhapi) store(project, env, key, value string) *fSecret {
	k := project + "/" + env + "/" + key
	s := f.secrets[k]
	if s == nil {
		s = &fSecret{ID: f.id("s"), Key: key, Env: env, Project: project, ValueType: "STRING"}
		f.secrets[k] = s
	}
	s.Value, s.Version, s.Updated = value, s.Version+1, time.Now().UTC()
	return s
}

func (f *fakeOhapi) secret(p *fProject, env, key string) *fSecret {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.secrets[p.ID+"/"+env+"/"+key]
}

func (f *fakeOhapi) count(method, pathPrefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.requests {
		if r.Method == method && strings.HasPrefix(r.Path, pathPrefix) {
			n++
		}
	}
	return n
}

func (f *fakeOhapi) requestsMatching(method, suffix string) []fakeRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []fakeRequest
	for _, r := range f.requests {
		if r.Method == method && strings.HasSuffix(r.Path, suffix) {
			out = append(out, r)
		}
	}
	return out
}

// approve applies a queued change request, as a second admin would in the dashboard.
func (f *fakeOhapi) approve(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cr := f.crs[id]
	cr.apply()
	cr.Status = "APPLIED"
}

func (f *fakeOhapi) resolve(id, status, note string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.crs[id].Status, f.crs[id].Note = status, &note
}

func (f *fakeOhapi) queue(w http.ResponseWriter, key string, apply func()) {
	cr := &fCR{ID: f.id("r"), Status: "PENDING", apply: apply}
	f.crs[cr.ID] = cr
	w.Header().Set("Location", "/api/v1/change-requests/"+cr.ID)
	f.reply(w, 202, map[string]any{"key": key, "pending": true, "changeRequestId": cr.ID})
}

func (f *fakeOhapi) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	raw := new(strings.Builder)
	if r.Body != nil {
		buf := make([]byte, 1<<16)
		for {
			n, err := r.Body.Read(buf)
			raw.Write(buf[:n])
			if err != nil {
				break
			}
		}
	}
	f.requests = append(f.requests, fakeRequest{Method: r.Method, Path: r.URL.Path, Header: r.Header.Clone(), Body: raw.String()})

	if r.Header.Get("Authorization") != "Bearer "+f.token {
		f.fail(w, 401, "Unauthorized")
		return
	}
	var body map[string]any
	_ = json.Unmarshal([]byte(raw.String()), &body)

	seg := strings.Split(strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1"), "/"), "/")
	switch {
	case seg[0] == "organizations":
		f.organizations(w, seg)
	case seg[0] == "change-requests" && len(seg) == 2 && r.Method == "GET":
		cr := f.crs[seg[1]]
		if cr == nil {
			f.fail(w, 404, "Change request not found")
			return
		}
		status := cr.Status
		if len(f.crStatusSeq) > 0 {
			i := f.crPolls
			if i >= len(f.crStatusSeq) {
				i = len(f.crStatusSeq) - 1
			}
			status = f.crStatusSeq[i]
			f.crPolls++
			cr.Status = status
			if status == "APPLIED" && cr.apply != nil {
				cr.apply()
				cr.apply = nil
			}
		}
		f.reply(w, 200, map[string]any{"id": cr.ID, "status": status, "note": cr.Note})
	case seg[0] == "projects":
		f.projectsRoute(w, r, seg, body)
	default:
		f.fail(w, 404, "Not found")
	}
}

func (f *fakeOhapi) organizations(w http.ResponseWriter, seg []string) {
	org := map[string]any{"id": "corg00000000000000000001", "name": "Fake", "slug": "fake", "role": "ADMIN",
		"requireDualControlOnProduction": f.dualControl, "productionApprovalQuorum": 1}
	if len(seg) == 2 {
		if seg[1] != "corg00000000000000000001" {
			f.fail(w, 404, "Organization not found")
			return
		}
		f.reply(w, 200, org)
		return
	}
	f.reply(w, 200, map[string]any{"data": []any{org}, "page": 1, "pageSize": 500, "total": 1, "totalPages": 1})
}

func (f *fakeOhapi) projectsRoute(w http.ResponseWriter, r *http.Request, seg []string, body map[string]any) {
	if len(seg) == 1 {
		switch r.Method {
		case "GET":
			var list []any
			for _, p := range f.projects {
				list = append(list, map[string]any{"id": p.ID, "name": p.Name, "slug": p.Slug, "role": "ADMIN",
					"organization": map[string]any{"id": p.OrgID}, "environments": f.envList(p)})
			}
			f.reply(w, 200, map[string]any{"projects": list})
		case "POST":
			slug, _ := body["slug"].(string)
			for _, p := range f.projects {
				if p.Slug == slug {
					f.fail(w, 409, "A project with that slug already exists in this organization")
					return
				}
			}
			p := f.newProject(body["organizationId"].(string), body["name"].(string), slug)
			f.reply(w, 201, map[string]any{"id": p.ID, "name": p.Name, "slug": p.Slug, "organizationId": p.OrgID})
		}
		return
	}
	p := f.projects[seg[1]]
	if p == nil {
		f.fail(w, 404, "Project not found")
		return
	}
	if len(seg) == 2 {
		switch r.Method {
		case "GET":
			f.reply(w, 200, map[string]any{"id": p.ID, "name": p.Name, "slug": p.Slug, "organizationId": p.OrgID,
				"role": "ADMIN", "environments": f.envList(p), "createdAt": "2026-10-08T00:00:00.000Z"})
		case "PATCH":
			if v, ok := body["name"].(string); ok {
				p.Name = v
			}
			if v, ok := body["slug"].(string); ok {
				p.Slug = v
			}
			f.reply(w, 200, map[string]any{"id": p.ID, "name": p.Name, "slug": p.Slug})
		case "DELETE":
			if r.Header.Get("x-confirm-destroy") != p.Slug {
				f.fail(w, 422, "This destroys every secret underneath it. Send x-confirm-destroy with the exact name.")
				return
			}
			delete(f.projects, p.ID)
			f.reply(w, 200, map[string]any{"id": p.ID, "deleted": true})
		}
		return
	}
	if seg[2] != "environments" {
		f.fail(w, 404, "Not found")
		return
	}
	if len(seg) == 3 {
		name, _ := body["name"].(string)
		if _, dup := p.Envs[name]; dup {
			f.fail(w, 409, "An environment with that name already exists in this project")
			return
		}
		p.Envs[name] = f.id("e")
		f.reply(w, 201, map[string]any{"id": p.Envs[name], "name": name, "projectId": p.ID})
		return
	}
	env := seg[3]
	envID, ok := p.Envs[env]
	if !ok {
		f.fail(w, 404, "Environment not found")
		return
	}
	if len(seg) == 4 {
		switch r.Method {
		case "GET":
			f.reply(w, 200, map[string]any{"id": envID, "name": env, "projectId": p.ID})
		case "DELETE":
			if r.Header.Get("x-confirm-destroy") != env {
				f.fail(w, 422, "This destroys every secret underneath it. Send x-confirm-destroy with the exact name.")
				return
			}
			delete(p.Envs, env)
			f.reply(w, 200, map[string]any{"id": envID, "deleted": true})
		}
		return
	}
	if seg[4] != "secrets" {
		f.fail(w, 404, "Not found")
		return
	}
	f.secretsRoute(w, r, p, env, seg[5:], body)
}

func (f *fakeOhapi) envList(p *fProject) []any {
	var out []any
	for name, id := range p.Envs {
		out = append(out, map[string]any{"id": id, "name": name})
	}
	return out
}

func strOrNil(v any) *string {
	if s, ok := v.(string); ok {
		return &s
	}
	return nil
}

func (f *fakeOhapi) meta(s *fSecret) map[string]any {
	return map[string]any{"id": s.ID, "key": s.Key, "version": s.Version, "valueType": s.ValueType, "formatRegex": s.FormatRegex,
		"rotationDueAt": s.RotationDueAt, "expiresAt": s.ExpiresAt, "isReference": strings.Contains(s.Value, "${"),
		"updatedAt": s.Updated.Format("2006-01-02T15:04:05.000Z"), "environment": s.Env, "projectId": s.Project}
}

func (f *fakeOhapi) secretsRoute(w http.ResponseWriter, r *http.Request, p *fProject, env string, rest []string, body map[string]any) {
	production := env == "production"
	if r.Method != "GET" && production && r.Header.Get("x-confirm-production") != "true" {
		f.fail(w, 422, "Writes to production require confirmProduction: true (or header x-confirm-production: true)")
		return
	}
	apply := func(s *fSecret, b map[string]any, valueWrite bool) {
		if valueWrite {
			s.Value = b["value"].(string)
			if t, ok := b["valueType"].(string); ok {
				s.ValueType = t
			}
		}
		s.FormatRegex, s.RotationDueAt, s.ExpiresAt = strOrNil(b["formatRegex"]), strOrNil(b["rotationDueAt"]), strOrNil(b["expiresAt"])
		s.Version++
		s.Updated = time.Now().UTC()
	}

	if len(rest) == 0 { // collection: POST create
		key, _ := body["key"].(string)
		k := p.ID + "/" + env + "/" + key
		if f.secrets[k] != nil {
			f.fail(w, 409, "A secret with that key already exists in this environment")
			return
		}
		create := func() {
			s := &fSecret{ID: f.id("s"), Key: key, Env: env, Project: p.ID, ValueType: "STRING"}
			f.secrets[k] = s
			apply(s, body, true)
			s.Version = 1
		}
		if production && f.dualControl {
			f.queue(w, key, create)
			return
		}
		create()
		f.reply(w, 201, map[string]any{"key": key, "id": f.secrets[k].ID, "version": 1, "created": true})
		return
	}

	key := rest[0]
	k := p.ID + "/" + env + "/" + key
	s := f.secrets[k]
	if len(rest) == 2 && rest[1] == "value" {
		f.valueHits++
		if f.failValuePath {
			f.fail(w, 500, "Something went wrong")
			return
		}
		if s == nil {
			f.fail(w, 404, "Secret not found")
			return
		}
		f.reply(w, 200, map[string]any{"key": key, "value": s.Value, "isReference": false, "resolved": false, "valueType": s.ValueType, "expiresAt": s.ExpiresAt})
		return
	}
	switch r.Method {
	case "GET":
		if s == nil {
			f.fail(w, 404, "Secret not found")
			return
		}
		if f.extraMetaWrites > 0 {
			s.Version += int64(f.extraMetaWrites)
			f.extraMetaWrites = 0
		}
		f.reply(w, 200, f.meta(s))
	case "PUT":
		if f.putError != "" {
			f.fail(w, 422, f.putError)
			return
		}
		if production && f.dualControl {
			f.queue(w, key, func() {
				if f.secrets[k] == nil {
					f.secrets[k] = &fSecret{ID: f.id("s"), Key: key, Env: env, Project: p.ID, ValueType: "STRING"}
				}
				apply(f.secrets[k], body, true)
			})
			return
		}
		created := s == nil
		if created {
			s = &fSecret{ID: f.id("s"), Key: key, Env: env, Project: p.ID, ValueType: "STRING"}
			f.secrets[k] = s
		}
		apply(s, body, true)
		if created {
			s.Version = 1
		}
		status := 200
		if created {
			status = 201
		}
		f.reply(w, status, map[string]any{"key": key, "version": s.Version, "created": created})
	case "PATCH":
		if s == nil {
			f.fail(w, 404, "Secret not found")
			return
		}
		if production && f.dualControl {
			// An approved metadata change appends a SecretVersion (applyChangeRequestIn).
			f.queue(w, key, func() { apply(s, body, false) })
			return
		}
		apply(s, body, false)
		s.Version-- // a direct metadata write appends no version
		f.reply(w, 200, map[string]any{"key": key, "updated": true})
	case "DELETE":
		if s == nil {
			f.fail(w, 404, "Secret not found")
			return
		}
		if production && f.dualControl {
			f.queue(w, key, func() { delete(f.secrets, k) })
			return
		}
		delete(f.secrets, k)
		f.reply(w, 200, map[string]any{"key": key, "deleted": true})
	}
}
