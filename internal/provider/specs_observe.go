// SPDX-FileCopyrightText: 2024-2026 Temps Contributors
// SPDX-License-Identifier: MIT OR Apache-2.0

package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/gotempsh/terraform-provider-temps/internal/client"
)

// Metric alert rules (nodes, managed services, OpenTelemetry) and
// OpenTelemetry dashboards.

// metricRuleFields are the fields node and managed service alert rules share.
func metricRuleFields(metricDesc, thresholdDesc string) []gfield {
	return []gfield{
		{Name: "name", Kind: kString, Required: true, Desc: "Name shown in notifications."},
		{Name: "metric_name", Kind: kString, Required: true, Desc: metricDesc},
		{Name: "threshold", Kind: kFloat, Required: true, Desc: thresholdDesc},
		{Name: "comparator", Kind: kString, Required: true, OneOf: []string{">", "<", ">=", "<="},
			Desc: "How the metric is compared with `threshold`."},
		{Name: "severity", Kind: kString, Required: true, OneOf: []string{"warning", "critical"}, Desc: "Severity of the alarm."},
		{Name: "for_duration_secs", Kind: kInt, Optional: true, Default: int64(0),
			Desc: "Seconds the breach must last before the alarm fires; `0` fires at once."},
		{Name: "enabled", Kind: kBool, Optional: true, Default: true, Desc: "Evaluate the rule."},
		{Name: "silenced_until", Kind: kString, Computed: true, Volatile: true, Desc: "Time the rule is silenced until, if it is."},
	}
}

// diskHealthNodeMetrics have default rules Temps creates again when a node has
// none of them left, so it refuses to delete them.
var diskHealthNodeMetrics = []string{"node.raid_degraded", "node.disk_wear_percent", "node.disk_media_errors"}

const nodeAlertRulePath = "/nodes/{node_id}/metrics/alert-rules/{id}"

var nodeAlertRuleSpec = &gspec{
	Name: "node_alert_rule",
	Desc: "An alert on a node's resource usage or disk health. A node has at most one rule per metric: to " +
		"manage a rule Temps already created (the control plane's defaults, a worker's disk-health rules), " +
		"import it.",
	DeleteNote: "Temps refuses to delete the control plane's rules and a worker's disk-health rules, because it " +
		"creates them again; destroying one of those disables it instead. Other rules are deleted.",
	Perms:   []string{"settings:read", "settings:write"},
	Parents: []string{"node_id"},
	Fields: append([]gfield{
		{Name: "node_id", Kind: kInt, Required: true, Path: true, ZeroOK: true,
			Desc: "ID of the node; `0` is the control plane."},
	}, metricRuleFields(
		"Metric watched: `node.cpu_percent`, `node.memory_percent`, `node.disk_percent`, `node.raid_degraded`, "+
			"`node.disk_wear_percent` or `node.disk_media_errors`.",
		"Threshold: 0-100 for a usage percentage, 0 or more for a disk-health metric.")...),
	Create: gop{Method: http.MethodPost, Path: "/nodes/{node_id}/metrics/alert-rules"},
	Read:   gop{Path: nodeAlertRulePath},
	Update: gop{Method: http.MethodPatch, Path: nodeAlertRulePath},
	DeleteHook: func(ctx context.Context, c *client.Client, v gvals, id string) error {
		p := renderPath(nodeAlertRulePath, v, id)
		if scalarString(v["node_id"]) == "0" || slices.Contains(diskHealthNodeMetrics, scalarString(v["metric_name"])) {
			_, err := c.Raw(ctx, http.MethodPatch, p, nil, map[string]any{"enabled": false})
			return err
		}
		_, err := c.Raw(ctx, http.MethodDelete, p, nil, nil)
		return err
	},
}

const serviceAlertRulesPath = "/external-services/{service_id}/metrics/alert-rules"

var serviceAlertRuleSpec = &gspec{
	Name: "service_alert_rule",
	Desc: "An alert on a metric of a managed service (`temps_service`), such as its connection count or " +
		"replication lag. The service needs metric collection turned on for the rule to be evaluated.",
	Perms:   []string{"external_services:read", "external_services:write"},
	Parents: []string{"service_id"},
	Fields: append([]gfield{
		{Name: "service_id", Kind: kInt, Required: true, Path: true, Desc: "ID of the managed service."},
	}, metricRuleFields("Metric watched, as collected for the service's engine.", "Threshold the metric is compared with.")...),
	Create: gop{Method: http.MethodPost, Path: serviceAlertRulesPath},
	Read:   gop{Path: serviceAlertRulesPath},
	List:   true,
	Update: gop{Method: http.MethodPut, Path: serviceAlertRulesPath + "/{id}"},
	Delete: gop{Method: http.MethodDelete, Path: serviceAlertRulesPath + "/{id}"},
}

// projectQuery scopes a by-ID request to the owning project, as the
// OpenTelemetry endpoints require.
func projectQuery(v gvals) url.Values {
	return url.Values{"project_id": {scalarString(v["project_id"])}}
}

var otelPerms = []string{"otel:read", "otel:write"}

// What Temps uses for an alert rule's series settings left out of a create
// (its update leaves them unchanged, so they are Terraform defaults too), and
// the series it gives a log alert (temps-otel's metric alert service).
const (
	defaultMaxSeries        = 20
	defaultGroupedThreshold = 5
	logAlertMetricName      = "logs.matched_lines"
	logAlertAggregation     = "count"
)

// validateOtelAlertRule refuses what Temps would silently rewrite: a log
// alert's series is named by Temps and counts lines, so a configured
// metric_name or another aggregation would come back different from the plan.
func validateOtelAlertRule(v gvals, diags *diag.Diagnostics) {
	// Temps refuses 0 and below.
	if d, ok := v["for_duration_secs"].(types.Int64); ok && known(d) && d.ValueInt64() < 1 {
		diags.AddAttributeError(path.Root("for_duration_secs"), "Invalid for_duration_secs",
			fmt.Sprintf("for_duration_secs must be at least 1, got %d.", d.ValueInt64()))
	}
	src, ok := v["source"].(types.String)
	if !ok || !known(src) {
		return
	}
	var doc map[string]any
	if json.Unmarshal([]byte(src.ValueString()), &doc) != nil || doc["kind"] != "logs" {
		return
	}
	if m, ok := v["metric_name"].(types.String); ok && known(m) {
		diags.AddAttributeError(path.Root("metric_name"), "metric_name is not used by a log alert",
			"A rule whose source is a saved log search watches the matching line count, which Temps names `"+
				logAlertMetricName+"`. Remove metric_name.")
	}
	if a, ok := v["aggregation"].(types.String); ok && known(a) && a.ValueString() != logAlertAggregation {
		diags.AddAttributeError(path.Root("aggregation"), "A log alert counts lines",
			fmt.Sprintf("A rule whose source is a saved log search must use aggregation = %q, not %q.",
				logAlertAggregation, a.ValueString()))
	}
}

var otelAlertRuleSpec = &gspec{
	Name: "otel_alert_rule",
	Desc: "An alert on an OpenTelemetry metric a project sends to Temps, or on the number of log lines " +
		"matching a saved search. Today only the `static` detector is evaluated.",
	Perms:   otelPerms,
	Parents: []string{"project_id"},
	Fields: []gfield{
		{Name: "project_id", Kind: kInt, Required: true, CreateOnly: true, Desc: "ID of the project."},
		{Name: "name", Kind: kString, Required: true, Desc: "Name of the rule."},
		{Name: "metric_name", Kind: kString, Optional: true, Volatile: true,
			Desc: "OpenTelemetry metric watched. Required unless `source` is a saved log search: leave it unset " +
				"there, Temps names that series `" + logAlertMetricName + "`."},
		{Name: "aggregation", Kind: kString, Required: true,
			OneOf: []string{"avg", "sum", "min", "max", "count", "rate", "p50", "p90", "p95", "p99"},
			Desc:  "How the metric's points in a window are combined. A log alert counts lines: use `count`."},
		{Name: "source", Kind: kJSON, Optional: true, Default: `{"kind":"metric"}`, Subset: true,
			Desc: "What the rule watches: `jsonencode({ kind = \"metric\" })` (the default) or " +
				"`jsonencode({ kind = \"logs\", saved_search_id = 3 })`."},
		{Name: "detection_config", Kind: kJSON, Required: true, Subset: true,
			Desc: "The detector, for example `jsonencode({ kind = \"static\", comparator = \"gt\", threshold = 500 })`. " +
				"Comparators: `gt`, `gte`, `lt`, `lte`."},
		{Name: "window_secs", Kind: kInt, Required: true, Desc: "Length of the window the metric is aggregated over, in seconds."},
		{Name: "for_duration_secs", Kind: kInt, Required: true,
			Desc: "Seconds the breach must last before the alarm fires, at least 1."},
		{Name: "severity", Kind: kString, Required: true, OneOf: []string{"info", "warning", "critical"}, Desc: "Severity of the alarm."},
		{Name: "enabled", Kind: kBool, Optional: true, Default: true, Desc: "Evaluate the rule."},
		{Name: "label_filters", Kind: kJSON, Optional: true, Default: "[]",
			Desc: "Label equality filters, all of which must match: `jsonencode([[\"region\", \"eu\"]])`. At most 10. " +
				"The default, `[]`, matches every series."},
		{Name: "group_by", Kind: kStringList, Optional: true, Default: []string{},
			Desc: "Label keys to break the metric down by, at most 2. The default, `[]`, watches the aggregate."},
		{Name: "dynamic_alerts", Kind: kBool, Optional: true, Default: false,
			Desc: "With `group_by`, fire one alarm per breaching series instead of one for the aggregate. Defaults to `false`."},
		{Name: "max_series", Kind: kInt, Optional: true, Default: int64(defaultMaxSeries),
			Desc: fmt.Sprintf("Most series evaluated with `dynamic_alerts`, 1-100. Defaults to `%d`.", defaultMaxSeries)},
		{Name: "grouped_notification_threshold", Kind: kInt, Optional: true, Default: int64(defaultGroupedThreshold),
			Desc: fmt.Sprintf("When more series than this start firing at once, only the first notification gets charts, "+
				"1-1000. Defaults to `%d`.", defaultGroupedThreshold)},
		{Name: "detection_kind", Kind: kString, Computed: true, Volatile: true,
			Desc: "Kind of the detector, taken from `detection_config`."},
		{Name: "last_state", Kind: kString, Computed: true, Volatile: true, Desc: "`ok`, `firing` or `unknown`."},
	},
	Validate: validateOtelAlertRule,
	Create:   gop{Method: http.MethodPost, Path: "/otel/alerts"},
	Read:     gop{Path: "/otel/alerts/{id}", Query: projectQuery},
	Update:   gop{Method: http.MethodPatch, Path: "/otel/alerts/{id}", Query: projectQuery},
	Delete:   gop{Method: http.MethodDelete, Path: "/otel/alerts/{id}", Query: projectQuery},
}

// The keys Temps keeps in a dashboard layout (temps-otel's DashboardLayout,
// DashboardSection and DashboardTile). It drops any other key without an
// error, so the layout read back would differ from the configured one.
var (
	dashboardLayoutKeys  = []string{"sections"}
	dashboardSectionKeys = []string{"id", "title", "tiles"}
	dashboardTileKeys    = []string{"id", "metric_name", "aggregation", "title", "label_filters", "group_by", "source"}
)

// validateOtelDashboard refuses layout keys Temps would drop.
func validateOtelDashboard(v gvals, diags *diag.Diagnostics) {
	l, ok := v["layout"].(types.String)
	if !ok || !known(l) {
		return
	}
	var layout map[string]any
	if json.Unmarshal([]byte(l.ValueString()), &layout) != nil {
		return // the attribute's own validator reports it
	}
	unknownKeys := func(where string, obj map[string]any, allowed []string) {
		for _, k := range sortedKeys(obj) {
			if !slices.Contains(allowed, k) {
				diags.AddAttributeError(path.Root("layout"), "Unknown dashboard layout key",
					fmt.Sprintf("%s has %q, which Temps does not store; it accepts %s.", where, k, "`"+joinTicks(allowed)+"`"))
			}
		}
	}
	unknownKeys("The layout", layout, dashboardLayoutKeys)
	sections, _ := layout["sections"].([]any)
	for i, s := range sections {
		section, _ := s.(map[string]any)
		unknownKeys(fmt.Sprintf("Section %d", i+1), section, dashboardSectionKeys)
		tiles, _ := section["tiles"].([]any)
		for j, t := range tiles {
			tile, _ := t.(map[string]any)
			unknownKeys(fmt.Sprintf("Tile %d of section %d", j+1, i+1), tile, dashboardTileKeys)
		}
	}
}

var otelDashboardSpec = &gspec{
	Name:    "otel_dashboard",
	Desc:    "A saved dashboard of a project's OpenTelemetry metrics and logs: sections of chart tiles.",
	Perms:   otelPerms,
	Parents: []string{"project_id"},
	Fields: []gfield{
		{Name: "project_id", Kind: kInt, Required: true, CreateOnly: true, Desc: "ID of the project."},
		{Name: "name", Kind: kString, Required: true, Desc: "Name of the dashboard."},
		{Name: "layout", Kind: kJSON, Required: true, Subset: true,
			Desc: "Sections and their tiles: `jsonencode({ sections = [{ id = \"http\", title = \"HTTP\", tiles = [...] }] })`. " +
				"A tile has `id`, `metric_name`, `aggregation` and optionally `title`, `label_filters`, `group_by` and " +
				"`source`. Values Temps fills in for a tile left out of the configuration are not compared."},
	},
	Validate: validateOtelDashboard,
	Create:   gop{Method: http.MethodPost, Path: "/otel/dashboards"},
	Read:     gop{Path: "/otel/dashboards/{id}", Query: projectQuery},
	Update:   gop{Method: http.MethodPatch, Path: "/otel/dashboards/{id}", Query: projectQuery},
	Delete:   gop{Method: http.MethodDelete, Path: "/otel/dashboards/{id}", Query: projectQuery},
}

// targetMonitorSpec is an uptime monitor of a target outside Temps.
var targetMonitorSpec = &gspec{
	Name: "target_monitor",
	Desc: "An uptime monitor of a target outside Temps: an HTTP(S) URL, a TCP or TLS `host:port`, or a DNS name, " +
		"checked from the control plane and, with `probe_from_nodes`, from up to four worker nodes too. Show it on a " +
		"`temps_status_page` like a `temps_monitor`. Every argument changes in place, keeping the monitor's ID and uptime " +
		"history. Needs Temps v0.1.0-beta.63 or newer.",
	Perms:   monitorPermissions,
	Parents: []string{"project_id"},
	Fields: []gfield{
		{Name: "project_id", Kind: kInt, Required: true, Path: true, Desc: "ID of the project the monitor belongs to."},
		{Name: "name", Kind: kString, Required: true, Desc: "Name shown in the console and on status pages."},
		{Name: "target", Kind: kString, Required: true, Read: "check.target",
			Desc: "What to check: a URL for `http`, `host:port` for `tcp` and `tls` (`tls` defaults to port 443), a host " +
				"name for `dns`. It must have a public address."},
		{Name: "check", Kind: kJSON, Required: true, Subset: true, Read: "check.check",
			Desc: "How to check it, one shape per `kind`: `jsonencode({ kind = \"http\", method = \"GET\", expected_status = " +
				"[\"2xx\"], keyword = { contains = \"ok\" } })`, `jsonencode({ kind = \"tcp\" })`, `jsonencode({ kind = \"tls\", " +
				"warn_days = 14 })` or `jsonencode({ kind = \"dns\", record_type = \"A\", expected = [\"203.0.113.7\"] })`. " +
				"Settings left out take Temps' defaults and are not compared; importing a monitor whose configuration leaves out " +
				"`method`, `expected_status` or `expected` at their defaults plans no change.",
			SubsetDefaults: map[string]any{"method": "GET", "expected_status": []any{}, "expected": []any{}}},
		{Name: "request", Kind: kJSON, Clearable: true, Sensitive: true, Read: "-", ClearWith: map[string]any{"headers": []any{}},
			Desc: "Headers and body of an `http` check, stored encrypted and never returned: " +
				"`jsonencode({ headers = [{ name = \"Authorization\", value = \"Bearer ${var.token}\" }], body = \"{}\" })`. " +
				"Removing it removes them."},
		{Name: "check_interval_seconds", Kind: kInt, Optional: true, Default: int64(60),
			Desc: "Seconds between checks, at least 30."},
		{Name: "probe_from_nodes", Kind: kBool, Optional: true, Default: false,
			Desc: "Also check from up to four online worker nodes, and count the monitor down only when most locations agree."},
		{Name: "is_active", Kind: kBool, Optional: true, Default: true,
			Desc: "Whether the monitor runs. `false` pauses it, keeping its settings and uptime history."},
		{Name: "monitor_id", Kind: kInt, Computed: true, Read: "id",
			Desc: "Numeric ID of the monitor, for `monitors` of a `temps_status_page`."},
		{Name: "header_names", Kind: kStringList, Computed: true, Volatile: true, Read: "check.header_names",
			Desc: "Names of the request headers Temps holds."},
		{Name: "check_kind", Kind: kString, Computed: true, Volatile: true, Desc: "`http`, `tcp`, `tls` or `dns`."},
		{Name: "monitor_url", Kind: kString, Computed: true, Volatile: true, Desc: "What is checked, as Temps shows it."},
	},
	Validate: func(v gvals, diags *diag.Diagnostics) {
		if iv, ok := v["check_interval_seconds"].(types.Int64); ok && known(iv) && iv.ValueInt64() < 30 {
			diags.AddAttributeError(path.Root("check_interval_seconds"), "Interval too short",
				"Temps checks a monitor at most every 30 seconds and stores a shorter interval as 30; set 30 or more.")
		}
	},
	Create: gop{Method: http.MethodPost, Path: "/projects/{project_id}/monitors/targets"},
	Read:   gop{Path: "/monitors/{id}"},
	Update: gop{Method: http.MethodPatch, Path: "/projects/{project_id}/monitors/{id}/target"},
	Delete: gop{Method: http.MethodDelete, Path: "/monitors/{id}"},
	// Settings left out come back as null; drop them so an imported
	// monitor matches a configuration that leaves them out too.
	Normalize: func(obj map[string]any) {
		outer, _ := obj["check"].(map[string]any)
		if check, ok := outer["check"].(map[string]any); ok {
			for k, v := range check {
				if v == nil {
					delete(check, k)
				}
			}
		}
	},
	// A monitor of a Temps environment has no target: it is a temps_monitor.
	Gone: func(obj map[string]any) bool { return obj["check"] == nil },
	// Temps creates monitors running: a paused one is paused right after.
	BodyHook: func(body map[string]any, _ gvals, create bool) {
		if create {
			delete(body, "is_active")
		}
	},
	AfterWrite: func(ctx context.Context, c *client.Client, plan, prior gvals, id string) error {
		active, _ := plan["is_active"].(types.Bool)
		if prior != nil || !known(active) || active.ValueBool() {
			return nil
		}
		_, err := c.Raw(ctx, http.MethodPatch, "/projects/"+scalarString(plan["project_id"])+"/monitors/"+url.PathEscape(id)+"/target",
			nil, map[string]any{"is_active": false})
		return err
	},
}

// logSavedSearchSpec is a saved search over a project's logs, which log
// alerts count (a metric alert rule with a `logs` source).
var logSavedSearchSpec = &gspec{
	Name: "log_saved_search",
	Desc: "A saved search over a project's logs. Pin it in the console, or alert on how many log lines it matches with " +
		"a `temps_otel_alert_rule` whose `source` is `jsonencode({ kind = \"logs\", saved_search_id = <saved_search_id> })`. Temps " +
		"refuses to delete a search that alert rules still count. Needs Temps v0.1.0-beta.63 or newer.",
	Perms:   []string{"logs:read", "logs:write"},
	Parents: []string{"project_id"},
	Fields: []gfield{
		{Name: "project_id", Kind: kInt, Required: true, Path: true, Desc: "ID of the project."},
		{Name: "name", Kind: kString, Required: true, Desc: "Name of the search, unique within the project."},
		{Name: "description", Kind: kString, Clearable: true, ClearWith: "", Desc: "What the search is for."},
		{Name: "query", Kind: kJSON, Optional: true, Default: "{}", Subset: true, SubsetCanon: dropUnsetLogFilters,
			Desc: "The filters: `jsonencode({ levels = [\"ERROR\"], text = \"timeout\", envs = [\"production\"], attrs = " +
				"[\"http.status_code>499\"] })`, with levels among `TRACE`, `DEBUG`, `INFO`, `WARN` and `ERROR`. Also `source` (`collected`, `application` or `service`), `services`, " +
				"`external_service_ids`, `container_ids`, `node_ids` and `deploy_id`. Empty matches every log line of the " +
				"project. Filters left out are cleared; ones added outside Terraform are not detected."},
		{Name: "time_range", Kind: kString, Optional: true, Default: "1h", OneOf: []string{"15m", "1h", "6h", "24h", "7d", "30d"},
			Desc: "Window the console opens the search with."},
		{Name: "pinned", Kind: kBool, Optional: true, Default: false, Desc: "Sort the search first in the console."},
		{Name: "saved_search_id", Kind: kInt, Computed: true, Read: "id",
			Desc: "Numeric ID of the search, for the `source` of a `temps_otel_alert_rule`."},
		{Name: "alert_count", Kind: kInt, Computed: true, Volatile: true, Desc: "Alert rules counting this search."},
	},
	// Unset filters come back as null or empty lists; drop them so an
	// imported search matches the configured query.
	Normalize: func(obj map[string]any) {
		if q, ok := obj["query"].(map[string]any); ok {
			dropUnsetLogFilters(q)
		}
	},
	Create: gop{Method: http.MethodPost, Path: "/projects/{project_id}/logs/saved-searches"},
	Read:   gop{Path: "/projects/{project_id}/logs/saved-searches/{id}"},
	Update: gop{Method: http.MethodPatch, Path: "/projects/{project_id}/logs/saved-searches/{id}"},
	Delete: gop{Method: http.MethodDelete, Path: "/projects/{project_id}/logs/saved-searches/{id}"},
}

// dropUnsetLogFilters removes the saved-search filters that mean "not set":
// null, an empty list, and `source = "collected"` (Temps' default). It is
// applied to both the server's query and the configured one, so writing a
// default explicitly matches a server that leaves it out.
func dropUnsetLogFilters(q map[string]any) {
	for k, v := range q {
		if l, isList := v.([]any); v == nil || (isList && len(l) == 0) || (k == "source" && v == "collected") {
			delete(q, k)
		}
	}
}
