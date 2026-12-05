// SPDX-FileCopyrightText: 2024-2026 Temps Contributors
// SPDX-License-Identifier: MIT OR Apache-2.0

package provider

import (
	"fmt"
	"net/http"
	"strings"
)

func init() { moreRoutes = append(moreRoutes, (*moreFake).emailDomainRoutes) }

// emailProviders are the active email providers the fake knows.
var emailProviders = []int64{4}

// emailDomainRoutes serve sender domains: registered for the instance, or
// for one project (Temps from 2026-11-28 on), which is then granted it.
func (f *moreFake) emailDomainRoutes(h moreHandler) {
	domains := map[int64]map[string]any{}
	grants := map[int64][]int64{}
	create := func(w http.ResponseWriter, b map[string]any, provider any, project int64) {
		name, _ := b["domain"].(string)
		if name == "" {
			problem(w, http.StatusBadRequest, "Invalid domain", "domain is required")
			return
		}
		for _, d := range domains {
			if d["domain"] == name {
				problem(w, http.StatusConflict, "Domain already registered", fmt.Sprintf("Domain %s is already registered in Temps", name))
				return
			}
		}
		pid, _ := provider.(float64)
		known := false
		for _, p := range emailProviders {
			known = known || float64(p) == pid
		}
		if !known {
			problem(w, http.StatusNotFound, "Provider not found", fmt.Sprintf("Email provider %v not found", provider))
			return
		}
		id := f.next()
		d := map[string]any{"id": id, "provider_id": int64(pid), "domain": strings.ToLower(name), "status": "pending",
			"last_verified_at": nil, "verification_error": nil, "created_at": "2026-12-05T10:00:00Z", "updated_at": "2026-12-05T10:00:00Z"}
		domains[id] = d
		if project != 0 {
			grants[id] = append(grants[id], project)
		}
		d["records"] = []any{map[string]any{"record_type": "TXT", "name": "_temps." + name, "value": "v=temps1", "priority": nil, "status": "pending"}}
		writeJSON(w, http.StatusCreated, domainView(d))
	}
	h("POST /api/email-domains", func(w http.ResponseWriter, _ *http.Request, b map[string]any) {
		create(w, b, b["provider_id"], 0)
	})
	h("POST /api/projects/{pid}/email-domains", func(w http.ResponseWriter, r *http.Request, b map[string]any) {
		pid, ok := knownParent(w, r, "pid", "project", moreProjects)
		if !ok {
			return
		}
		provider := b["provider_id"]
		if provider == nil {
			if len(emailProviders) != 1 {
				problem(w, http.StatusBadRequest, "Provider required", "provider_id is required when several providers are active")
				return
			}
			provider = float64(emailProviders[0])
		}
		create(w, b, provider, pid)
	})
	h("GET /api/email-domains/{id}", func(w http.ResponseWriter, r *http.Request, _ map[string]any) {
		d, ok := domains[pathID(r, "id")]
		if !ok {
			notFound(w, "email domain", r.PathValue("id"))
			return
		}
		writeJSON(w, http.StatusOK, domainView(d))
	})
	h("DELETE /api/email-domains/{id}", func(w http.ResponseWriter, r *http.Request, _ map[string]any) {
		if _, ok := domains[pathID(r, "id")]; !ok {
			notFound(w, "email domain", r.PathValue("id"))
			return
		}
		delete(domains, pathID(r, "id"))
		delete(grants, pathID(r, "id"))
		w.WriteHeader(http.StatusNoContent)
	})
	f.emailGrants = func(id int64) []int64 { return grants[id] }
	f.emailDomainCount = func() int { return len(domains) }
}

// domainView is a domain as Temps returns it, with its DNS records.
func domainView(d map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range d {
		if k != "records" {
			out[k] = v
		}
	}
	return map[string]any{"domain": out, "dns_records": d["records"]}
}
