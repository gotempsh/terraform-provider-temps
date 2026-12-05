// SPDX-FileCopyrightText: 2024-2026 Temps Contributors
// SPDX-License-Identifier: MIT OR Apache-2.0

package provider

import (
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

func init() { moreRoutes = append(moreRoutes, (*moreFake).syncRoutes) }

// syncState holds what the endpoints added to Temps from 2026-11-27 on keep:
// target monitors, log saved searches, egress recording, private ingress and
// the public ingress lease of worker nodes.
type syncState struct {
	targets  map[int64]map[string]any
	searches map[int64]map[string]any
	egress   map[int64]bool // environment -> recording
	consent  map[string]any // nil until given
	ingress  map[int64]map[string]any
	// noLease answers like Temps before 2026-12-03: no lease in the node
	// settings and no lease endpoint.
	noLease bool
}

// Environments the fake knows, by project; 31 is a Docker Compose
// environment, which cannot record its outbound connections.
var syncEnvironments = map[int64]int64{30: 8, 31: 8}

func (f *moreFake) syncRoutes(h moreHandler) {
	st := &syncState{
		targets: map[int64]map[string]any{}, searches: map[int64]map[string]any{},
		egress: map[int64]bool{}, ingress: map[int64]map[string]any{},
	}
	f.sync = st
	f.targetMonitorRoutes(h, st)
	f.logSearchRoutes(h, st)
	egressRoutes(h, st)
	privateIngressRoutes(h, st)
	nodeIngressRoutes(h, st)
}

// ------------------------------------------------------------ target monitors

// checkWithDefaults fills in what Temps stores for settings a check leaves
// out, so the provider has to compare only the configured ones.
func checkWithDefaults(c map[string]any) (map[string]any, error) {
	out := copyDoc(c)
	switch out["kind"] {
	case "http":
		if _, ok := out["method"]; !ok {
			out["method"] = "GET"
		}
		if _, ok := out["expected_status"]; !ok {
			out["expected_status"] = []any{}
		}
		if kw, set := out["keyword"]; set && kw != nil {
			m, ok := kw.(map[string]any)
			if _, hasText := m["text"].(string); !ok || !hasText {
				return nil, fmt.Errorf("check: missing field `text`")
			}
			if _, ok := m["present"]; !ok {
				m["present"] = true
			}
		}
		for _, k := range []string{"degraded_after_ms", "keyword", "timeout_ms"} {
			if _, ok := out[k]; !ok {
				out[k] = nil // unset settings come back as null
			}
		}
	case "tcp", "tls":
		if _, ok := out["timeout_ms"]; !ok {
			out["timeout_ms"] = nil
		}
		if out["kind"] == "tls" {
			if _, ok := out["warn_days"]; !ok {
				out["warn_days"] = float64(14)
			}
		}
	case "dns":
		if _, ok := out["record_type"]; !ok {
			return nil, fmt.Errorf("a dns check needs record_type")
		}
		if _, ok := out["expected"]; !ok {
			out["expected"] = []any{}
		}
	default:
		return nil, fmt.Errorf("unknown check kind %v", out["kind"])
	}
	return out, nil
}

func headerNames(req any) []any {
	names := []any{}
	m, _ := req.(map[string]any)
	hs, _ := m["headers"].([]any)
	for _, h := range hs {
		if hm, ok := h.(map[string]any); ok {
			names = append(names, hm["name"])
		}
	}
	return names
}

func (f *moreFake) targetMonitorRoutes(h moreHandler, st *syncState) {
	apply := func(w http.ResponseWriter, m, b map[string]any) bool {
		view, _ := m["check"].(map[string]any)
		if v, ok := b["name"]; ok && v != nil {
			m["name"] = v
		}
		if v, ok := b["target"]; ok && v != nil {
			view["target"] = v
			m["monitor_url"] = v
		}
		if c, ok := b["check"].(map[string]any); ok {
			full, err := checkWithDefaults(c)
			if err != nil {
				problem(w, http.StatusBadRequest, "Invalid check", err.Error())
				return false
			}
			view["check"] = full
			m["check_kind"] = full["kind"]
			m["monitor_type"] = full["kind"]
		}
		if v, ok := b["check_interval_seconds"].(float64); ok {
			m["check_interval_seconds"] = max(v, 30)
		}
		if v, ok := b["probe_from_nodes"].(bool); ok {
			m["probe_from_nodes"] = v
		}
		if v, ok := b["is_active"].(bool); ok {
			m["is_active"] = v
		}
		if req, ok := b["request"]; ok && req != nil {
			view["header_names"] = headerNames(req)
			body, _ := req.(map[string]any)["body"].(string)
			view["has_body"] = body != ""
		}
		return true
	}
	h("POST /api/projects/{pid}/monitors/targets", func(w http.ResponseWriter, r *http.Request, b map[string]any) {
		pid, ok := knownParent(w, r, "pid", "project", moreProjects)
		if !ok {
			return
		}
		m := map[string]any{"id": f.next(), "project_id": pid, "environment_id": nil, "is_active": true, "is_managed": false,
			"accepted_statuses": []any{}, "check_interval_seconds": float64(60), "probe_from_nodes": false,
			"check": map[string]any{"header_names": []any{}, "has_body": false}}
		if !apply(w, m, b) {
			return
		}
		st.targets[m["id"].(int64)] = m
		writeJSON(w, http.StatusCreated, m)
	})
	h("GET /api/monitors/{id}", func(w http.ResponseWriter, r *http.Request, _ map[string]any) {
		m, ok := st.targets[pathID(r, "id")]
		if !ok {
			notFound(w, "monitor", r.PathValue("id"))
			return
		}
		writeJSON(w, http.StatusOK, m)
	})
	h("PATCH /api/projects/{pid}/monitors/{id}/target", func(w http.ResponseWriter, r *http.Request, b map[string]any) {
		m, ok := st.targets[pathID(r, "id")]
		if !ok || fmt.Sprint(m["project_id"]) != r.PathValue("pid") {
			notFound(w, "monitor", r.PathValue("id"))
			return
		}
		if apply(w, m, b) {
			writeJSON(w, http.StatusOK, m)
		}
	})
	h("DELETE /api/monitors/{id}", func(w http.ResponseWriter, r *http.Request, _ map[string]any) {
		if _, ok := st.targets[pathID(r, "id")]; !ok {
			notFound(w, "monitor", r.PathValue("id"))
			return
		}
		delete(st.targets, pathID(r, "id"))
		w.WriteHeader(http.StatusNoContent)
	})
}

// -------------------------------------------------------- log saved searches

var savedSearchQueryKeys = []string{"source", "external_service_ids", "levels", "envs", "services", "container_ids",
	"node_ids", "deploy_id", "text", "attrs"}

// fullQuery is a query as Temps returns it: every filter, unset ones null
// or empty.
func fullQuery(q map[string]any) map[string]any {
	out := map[string]any{"source": "collected", "deploy_id": nil, "text": nil}
	for _, k := range savedSearchQueryKeys {
		if _, ok := out[k]; !ok {
			out[k] = []any{}
		}
	}
	for k, v := range q {
		out[k] = v
	}
	return out
}

func (f *moreFake) logSearchRoutes(h moreHandler, st *syncState) {
	validRange := func(w http.ResponseWriter, v any) bool {
		switch v {
		case "15m", "1h", "6h", "24h", "7d", "30d":
			return true
		}
		problem(w, http.StatusBadRequest, "Validation Error", fmt.Sprintf("Invalid saved search time range '%v'", v))
		return false
	}
	taken := func(pid int64, name any, except int64) bool {
		for id, s := range st.searches {
			if id != except && s["project_id"] == pid && strings.EqualFold(fmt.Sprint(s["name"]), fmt.Sprint(name)) {
				return true
			}
		}
		return false
	}
	// Like Temps, refuse unknown filters and levels not written as Temps
	// names them (upper case).
	validQuery := func(w http.ResponseWriter, q map[string]any) bool {
		for k, v := range q {
			if !slices.Contains(savedSearchQueryKeys, k) {
				problem(w, http.StatusUnprocessableEntity, "Invalid Request", fmt.Sprintf("query: unknown field `%s`", k))
				return false
			}
			if k != "levels" {
				continue
			}
			levels, _ := v.([]any)
			for i, l := range levels {
				if !slices.Contains([]any{"TRACE", "DEBUG", "INFO", "WARN", "ERROR"}, l) {
					problem(w, http.StatusUnprocessableEntity, "Invalid Request",
						fmt.Sprintf("query.levels[%d]: unknown variant `%v`, expected one of `TRACE`, `DEBUG`, `INFO`, `WARN`, `ERROR`", i, l))
					return false
				}
			}
		}
		return true
	}
	search := func(w http.ResponseWriter, r *http.Request) map[string]any {
		s, ok := st.searches[pathID(r, "id")]
		if !ok || fmt.Sprint(s["project_id"]) != r.PathValue("pid") {
			notFound(w, "saved search", r.PathValue("id"))
			return nil
		}
		return s
	}
	h("POST /api/projects/{pid}/logs/saved-searches", func(w http.ResponseWriter, r *http.Request, b map[string]any) {
		pid, ok := knownParent(w, r, "pid", "project", moreProjects)
		if !ok {
			return
		}
		if taken(pid, b["name"], 0) {
			problem(w, http.StatusConflict, "Conflict", fmt.Sprintf("A saved search named '%v' already exists", b["name"]))
			return
		}
		tr := b["time_range"]
		if tr == nil {
			tr = "1h"
		}
		if !validRange(w, tr) {
			return
		}
		q, _ := b["query"].(map[string]any)
		if !validQuery(w, q) {
			return
		}
		pinned, _ := b["pinned"].(bool)
		s := map[string]any{"id": f.next(), "project_id": pid, "name": b["name"], "description": b["description"],
			"query": fullQuery(q), "time_range": tr, "pinned": pinned, "alert_count": 0,
			"created_at": "2026-12-05T10:00:00Z", "updated_at": "2026-12-05T10:00:00Z"}
		st.searches[s["id"].(int64)] = s
		writeJSON(w, http.StatusCreated, s)
	})
	h("GET /api/projects/{pid}/logs/saved-searches/{id}", func(w http.ResponseWriter, r *http.Request, _ map[string]any) {
		if s := search(w, r); s != nil {
			writeJSON(w, http.StatusOK, s)
		}
	})
	h("PATCH /api/projects/{pid}/logs/saved-searches/{id}", func(w http.ResponseWriter, r *http.Request, b map[string]any) {
		s := search(w, r)
		if s == nil {
			return
		}
		if q, ok := b["query"].(map[string]any); ok && !validQuery(w, q) {
			return
		}
		if v, ok := b["name"]; ok && v != nil {
			if taken(s["project_id"].(int64), v, s["id"].(int64)) {
				problem(w, http.StatusConflict, "Conflict", fmt.Sprintf("A saved search named '%v' already exists", v))
				return
			}
			s["name"] = v
		}
		if v, ok := b["description"]; ok && v != nil {
			if v == "" {
				v = nil
			}
			s["description"] = v
		}
		if v, ok := b["time_range"]; ok && v != nil {
			if !validRange(w, v) {
				return
			}
			s["time_range"] = v
		}
		if v, ok := b["pinned"].(bool); ok {
			s["pinned"] = v
		}
		if q, ok := b["query"].(map[string]any); ok {
			s["query"] = fullQuery(q)
		}
		writeJSON(w, http.StatusOK, s)
	})
	h("DELETE /api/projects/{pid}/logs/saved-searches/{id}", func(w http.ResponseWriter, r *http.Request, _ map[string]any) {
		s := search(w, r)
		if s == nil {
			return
		}
		if n, _ := s["alert_count"].(int); n > 0 {
			problem(w, http.StatusConflict, "Saved Search In Use", "detach its alert rules first")
			return
		}
		delete(st.searches, s["id"].(int64))
		w.WriteHeader(http.StatusNoContent)
	})
}

// ---------------------------------------------------------- egress recording

func egressRoutes(h moreHandler, st *syncState) {
	env := func(w http.ResponseWriter, r *http.Request) (int64, bool) {
		eid := pathID(r, "eid")
		if pid, ok := syncEnvironments[eid]; !ok || strconv.FormatInt(pid, 10) != r.PathValue("pid") {
			notFound(w, "environment", r.PathValue("eid"))
			return 0, false
		}
		return eid, true
	}
	status := func(eid int64) map[string]any {
		s := map[string]any{"workload_kind": "environment", "workload_id": strconv.FormatInt(eid, 10),
			"enabled": st.egress[eid], "configured": true, "nodes": []any{}, "project_id": syncEnvironments[eid]}
		if eid == 31 {
			s["configured"], s["reason_code"], s["reason"] = false, "not_recordable", "Docker Compose containers are never sent through the egress proxy"
		}
		return s
	}
	path := "/api/projects/{pid}/environments/{eid}/egress-recording"
	h("GET "+path, func(w http.ResponseWriter, r *http.Request, _ map[string]any) {
		if eid, ok := env(w, r); ok {
			writeJSON(w, http.StatusOK, status(eid))
		}
	})
	h("PUT "+path, func(w http.ResponseWriter, r *http.Request, b map[string]any) {
		eid, ok := env(w, r)
		if !ok {
			return
		}
		on, isBool := b["enabled"].(bool)
		if !isBool {
			problem(w, http.StatusBadRequest, "Bad Request", "enabled is required")
			return
		}
		if on && eid == 31 {
			problem(w, http.StatusUnprocessableEntity, "Egress Recording Unavailable",
				"environment 31 cannot record its outbound connections: Docker Compose containers are never sent through the egress proxy")
			return
		}
		st.egress[eid] = on
		writeJSON(w, http.StatusOK, status(eid))
	})
}

// ----------------------------------------------------------- private ingress

func privateIngressRoutes(h moreHandler, st *syncState) {
	status := func() map[string]any {
		s := map[string]any{"available": true, "admit": []any{}, "networks": []any{}, "consent": st.consent,
			"serving": nil, "error": nil}
		if st.consent != nil {
			s["admit"] = st.consent["admit"]
			s["serving"] = st.consent["listen"]
		}
		return s
	}
	h("GET /api/settings/private-ingress", func(w http.ResponseWriter, _ *http.Request, _ map[string]any) {
		writeJSON(w, http.StatusOK, status())
	})
	h("PUT /api/settings/private-ingress", func(w http.ResponseWriter, _ *http.Request, b map[string]any) {
		if ts, _ := b["tailscale_serve"].(bool); ts {
			problem(w, http.StatusBadRequest, "Bad Request", "tailscale_serve must be false on the control plane")
			return
		}
		if co, _ := b["create_only"].(bool); co && st.consent != nil {
			problem(w, http.StatusConflict, "Consent Exists", "private ingress consent was already given; it was not changed")
			return
		}
		listen, _ := b["listen"].(string)
		var admit []any
		if a, ok := b["admit"].([]any); ok && len(a) > 0 {
			admit = a
		}
		switch listen {
		case "tailscale":
			if admit == nil {
				admit = []any{"100.64.0.0/10"}
			}
		default:
			ip, err := netip.ParseAddr(listen)
			if err != nil || !ip.IsPrivate() {
				problem(w, http.StatusBadRequest, "Bad Request", fmt.Sprintf("%q is not tailscale or a private address of this machine", listen))
				return
			}
			if admit == nil {
				p, _ := ip.Prefix(24)
				admit = []any{p.String()}
			}
		}
		st.consent = map[string]any{"listen": listen, "admit": admit, "tailscale_serve": false, "updated_at": "2026-12-05T10:00:00Z"}
		writeJSON(w, http.StatusOK, status())
	})
	h("DELETE /api/settings/private-ingress", func(w http.ResponseWriter, _ *http.Request, _ map[string]any) {
		st.consent = nil
		w.WriteHeader(http.StatusNoContent)
	})
}

// --------------------------------------------- node public ingress and lease

func nodeIngressRoutes(h moreHandler, st *syncState) {
	node := func(w http.ResponseWriter, r *http.Request) (map[string]any, bool) {
		id, ok := knownParent(w, r, "id", "node", moreNodes)
		if !ok {
			return nil, false
		}
		n, ok := st.ingress[id]
		if !ok {
			n = map[string]any{"node_id": id, "enabled": false, "http_port": float64(80), "https_port": float64(443),
				"listen_address": nil, "public_address": nil, "lease_secs": nil, "running": false,
				"agent_reports": true, "interfaces": []any{}, "private_on_tailscale": false, "behind_nat": false,
				"revision": "r1", "effective_lease_secs": float64(604800), "default_lease_secs": float64(604800)}
			st.ingress[id] = n
		}
		return n, true
	}
	view := func(n map[string]any) map[string]any {
		out := copyDoc(n)
		if st.noLease {
			delete(out, "lease_secs")
			delete(out, "effective_lease_secs")
			delete(out, "default_lease_secs")
		}
		return out
	}
	h("GET /api/internal/nodes/{id}/public-ingress/settings", func(w http.ResponseWriter, r *http.Request, _ map[string]any) {
		if n, ok := node(w, r); ok {
			writeJSON(w, http.StatusOK, view(n))
		}
	})
	h("PUT /api/internal/nodes/{id}/public-ingress/settings", func(w http.ResponseWriter, r *http.Request, b map[string]any) {
		n, ok := node(w, r)
		if !ok {
			return
		}
		for k := range b {
			switch k {
			case "enabled", "http_port", "https_port", "listen_address", "public_address", "expected_revision":
			default:
				problem(w, http.StatusBadRequest, "Bad Request", "unknown field `"+k+"`")
				return
			}
		}
		for _, k := range []string{"enabled", "http_port", "https_port", "listen_address", "public_address"} {
			if v, ok := b[k]; ok {
				n[k] = v
			}
		}
		n["running"] = n["enabled"]
		writeJSON(w, http.StatusOK, view(n))
	})
	h("PUT /api/internal/nodes/{id}/public-ingress/lease", func(w http.ResponseWriter, r *http.Request, b map[string]any) {
		if st.noLease { // no such route
			w.WriteHeader(http.StatusNotFound)
			return
		}
		n, ok := node(w, r)
		if !ok {
			return
		}
		v, present := b["lease_secs"]
		if !present {
			problem(w, http.StatusBadRequest, "Bad Request", "lease_secs is required")
			return
		}
		n["lease_secs"] = v
		n["effective_lease_secs"] = v
		if v == nil {
			n["effective_lease_secs"] = n["default_lease_secs"]
		}
		writeJSON(w, http.StatusOK, view(n))
	})
}
