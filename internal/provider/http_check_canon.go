// SPDX-FileCopyrightText: 2024-2026 Temps Contributors
// SPDX-License-Identifier: MIT OR Apache-2.0

package provider

import (
	"net/url"
	"reflect"
	"slices"
	"strings"
)

// Temps (from 2026-11-28 on) returns an HTTP check's recipe without its
// secrets: header values are left out (only `header_names`), and the value
// of a query parameter whose name suggests a credential is shown as `***`.
// The configured recipe is rewritten the same way before it is compared, so
// changes made outside Terraform show up while the secrets cannot.

// credentialQueryNameParts mark a query parameter as a credential, as in
// Temps.
var credentialQueryNameParts = []string{"key", "token", "secret", "pass", "pwd", "auth", "sig", "credential", "session"}

// redactedQueryValue replaces a credential in a compared URL. It is not
// `***`, which would make the whole URL look masked and match anything.
const redactedQueryValue = "redacted"

// canonCheckURL spells a check URL one way: credential query values
// redacted, scheme and host in lower case, no default port, `/` for an empty
// path, and the query encoded like Temps encodes it. Temps' rewrite of a URL
// gives the same result as the configured URL.
func canonCheckURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		// Temps drops the whole query of a URL it cannot parse.
		before, _, _ := strings.Cut(raw, "?")
		return before
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)
	if port := u.Port(); (u.Scheme == "https" && port == "443") || (u.Scheme == "http" && port == "80") {
		u.Host = u.Hostname()
	}
	if u.Path == "" && u.Opaque == "" {
		u.Path = "/"
	}
	if u.RawQuery != "" {
		var pairs []string
		for part := range strings.SplitSeq(u.RawQuery, "&") {
			if part == "" {
				continue
			}
			name, value, _ := strings.Cut(part, "=")
			name, value = formUnescape(name), formUnescape(value)
			lower := strings.ToLower(name)
			if value != "" && slices.ContainsFunc(credentialQueryNameParts, func(p string) bool { return strings.Contains(lower, p) }) {
				value = redactedQueryValue
			}
			pairs = append(pairs, formEscape(name)+"="+formEscape(value))
		}
		u.RawQuery = strings.Join(pairs, "&")
		u.ForceQuery = false
	}
	return u.String()
}

func formUnescape(s string) string {
	if v, err := url.QueryUnescape(s); err == nil {
		return v
	}
	return s
}

// formEscape is application/x-www-form-urlencoded as Temps writes it:
// letters, digits and `*-._` stay, a space becomes `+`.
func formEscape(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9', c == '*', c == '-', c == '.', c == '_':
			b.WriteByte(c)
		case c == ' ':
			b.WriteByte('+')
		default:
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&15])
		}
	}
	return b.String()
}

// httpCheckSpecDefaults are the recipe keys Temps always returns, with the
// value they have when not configured.
var httpCheckSpecDefaults = map[string]func() any{
	"header_names":      func() any { return []any{} },
	"credential_header": func() any { return nil },
	"credential_prefix": func() any { return "" },
	"expiration":        func() any { return nil },
	"numeric_rules":     func() any { return []any{} },
}

// canonHTTPCheckSpec rewrites a configured recipe into the shape Temps
// returns: header names instead of headers, the URL as canonCheckURL spells
// it, and left-out keys at their defaults, so a value set outside Terraform
// on one of them shows as a change. On the server's recipe it only
// canonicalizes the URL again.
func canonHTTPCheckSpec(m map[string]any) {
	if _, read := m["header_names"]; !read {
		headers, _ := m["headers"].(map[string]any)
		names := make([]string, 0, len(headers))
		for name := range headers {
			names = append(names, name)
		}
		slices.Sort(names)
		list := make([]any, len(names))
		for i, n := range names {
			list[i] = n
		}
		m["header_names"] = list
	}
	delete(m, "headers")
	if u, ok := m["url"].(string); ok {
		m["url"] = canonCheckURL(u)
	}
	for k, def := range httpCheckSpecDefaults {
		if _, set := m[k]; !set {
			m[k] = def()
		}
	}
}

// defaultLocalCheck is what Temps stores for a local check created without
// settings.
var defaultLocalCheck = map[string]any{"warning_days": []any{float64(30), float64(7), float64(1)}}

// canonLocalCheck fills in the default warning days.
func canonLocalCheck(m map[string]any) {
	if _, set := m["warning_days"]; !set {
		m["warning_days"] = defaultLocalCheck["warning_days"]
	}
}

// normalizeHTTPCheck prepares a check Temps returned for comparison with
// the configuration.
func normalizeHTTPCheck(obj map[string]any) {
	if spec, ok := obj["spec"].(map[string]any); ok {
		if u, ok := spec["url"].(string); ok {
			spec["url"] = canonCheckURL(u)
		}
	}
	// A local check without settings reads back with the defaults. Leaving
	// them out of the response keeps an unset `local` unset; the cost is
	// that settings reset to the defaults outside Terraform go unnoticed.
	if local, ok := obj["local"].(map[string]any); ok && isDefaultLocalCheck(local) {
		delete(obj, "local")
	}
}

func isDefaultLocalCheck(local map[string]any) bool {
	days, _ := local["warning_days"].([]any)
	got := make([]float64, 0, len(days))
	for _, d := range days {
		n, ok := numberInt(d)
		if !ok {
			return false
		}
		got = append(got, float64(n))
	}
	return len(local) == 1 && reflect.DeepEqual(got, []float64{30, 7, 1})
}
