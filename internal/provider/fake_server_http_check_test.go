// SPDX-FileCopyrightText: 2024-2026 Temps Contributors
// SPDX-License-Identifier: MIT OR Apache-2.0

package provider

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
)

func init() { moreRoutes = append(moreRoutes, (*moreFake).httpCheckRoutes) }

// httpCheckRoutes serve a project's credential checks. The view hides the
// recipe's secrets like Temps does: header values are left out and
// credential-like query values read `***`.
func (f *moreFake) httpCheckRoutes(h moreHandler) {
	f.httpChecks = map[int64]map[string]any{}
	save := func(w http.ResponseWriter, c, b map[string]any) bool {
		kind, _ := b["kind"].(string)
		if kind == "" {
			kind = "http"
		}
		spec, local := b["spec"], b["local"]
		switch {
		case kind == "http" && spec == nil:
			problem(w, http.StatusBadRequest, "Invalid check", "an http check needs a spec")
			return false
		case kind == "local" && spec != nil:
			problem(w, http.StatusBadRequest, "Invalid check", "a local check takes no spec")
			return false
		case kind == "local" && local == nil:
			local = map[string]any{"warning_days": []any{30, 7, 1}}
		case kind == "http":
			local = nil
		}
		c["name"], c["kind"], c["spec"], c["local"] = b["name"], kind, spec, local
		for _, k := range []string{"enabled", "interval_seconds"} {
			if v, set := b[k]; set && v != nil {
				c[k] = v
			}
		}
		for _, k := range []string{"secret_id", "env_var_id"} {
			c[k] = b[k]
		}
		return true
	}
	h("POST /api/projects/{pid}/http-checks", func(w http.ResponseWriter, r *http.Request, b map[string]any) {
		pid, ok := knownParent(w, r, "pid", "project", moreProjects)
		if !ok {
			return
		}
		c := map[string]any{"id": f.next(), "project_id": pid, "enabled": true, "interval_seconds": 86400}
		if save(w, c, b) {
			f.httpChecks[c["id"].(int64)] = c
			writeJSON(w, http.StatusCreated, f.httpCheckView(c))
		}
	})
	h("GET /api/projects/{pid}/http-checks", func(w http.ResponseWriter, r *http.Request, _ map[string]any) {
		pid, ok := knownParent(w, r, "pid", "project", moreProjects)
		if !ok {
			return
		}
		items := []any{}
		for _, id := range sortedIDs(f.httpChecks) {
			if c := f.httpChecks[id]; c["project_id"] == pid {
				items = append(items, f.httpCheckView(c))
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items), "page": 1, "page_size": 100})
	})
	h("PUT /api/projects/{pid}/http-checks/{id}", func(w http.ResponseWriter, r *http.Request, b map[string]any) {
		c, ok := f.httpChecks[pathID(r, "id")]
		if !ok {
			notFound(w, "HTTP check", r.PathValue("id"))
			return
		}
		if save(w, c, b) {
			writeJSON(w, http.StatusOK, f.httpCheckView(c))
		}
	})
	h("DELETE /api/projects/{pid}/http-checks/{id}", func(w http.ResponseWriter, r *http.Request, _ map[string]any) {
		delete(f.httpChecks, pathID(r, "id"))
		w.WriteHeader(http.StatusNoContent)
	})
}

func (f *moreFake) httpCheckView(c map[string]any) map[string]any {
	v := map[string]any{"has_credential": false, "automatic_provider": nil, "last_checked_at": nil}
	for _, k := range []string{"id", "project_id", "name", "kind", "enabled", "interval_seconds", "secret_id", "env_var_id"} {
		v[k] = c[k]
	}
	if f.legacyHTTPCheckView {
		return v
	}
	v["local"] = c["local"]
	v["spec"] = nil
	spec, ok := c["spec"].(map[string]any)
	if !ok {
		return v
	}
	headers, _ := spec["headers"].(map[string]any)
	names := []string{}
	for n := range headers {
		names = append(names, n)
	}
	slices.Sort(names)
	view := map[string]any{"url": fakeRedactURL(spec["url"].(string)), "method": spec["method"], "header_names": names,
		"credential_header": spec["credential_header"], "credential_prefix": "", "accepted_statuses": spec["accepted_statuses"],
		"expiration": spec["expiration"], "numeric_rules": []any{}}
	if p, set := spec["credential_prefix"]; set {
		view["credential_prefix"] = p
	}
	if r, set := spec["numeric_rules"]; set {
		view["numeric_rules"] = r
	}
	v["spec"] = view
	return v
}

// fakeRedactURL rewrites a URL like Temps' parser does (`/` for an empty
// path, the query re-encoded in order) with credential values as `***`.
func fakeRedactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return strings.SplitN(raw, "?", 2)[0]
	}
	if u.Path == "" {
		u.Path = "/"
	}
	if u.RawQuery == "" {
		return u.String()
	}
	var out []string
	for pair := range strings.SplitSeq(u.RawQuery, "&") {
		name, value, _ := strings.Cut(pair, "=")
		name, _ = url.QueryUnescape(name)
		value, _ = url.QueryUnescape(value)
		lower := strings.ToLower(name)
		for _, part := range []string{"key", "token", "secret", "pass", "pwd", "auth", "sig", "credential", "session"} {
			if value != "" && strings.Contains(lower, part) {
				value = "***"
			}
		}
		out = append(out, strings.ReplaceAll(url.QueryEscape(name)+"="+url.QueryEscape(value), "%2A", "*"))
	}
	u.RawQuery = strings.Join(out, "&")
	return u.String()
}
