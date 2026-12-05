// SPDX-FileCopyrightText: 2024-2026 Temps Contributors
// SPDX-License-Identifier: MIT OR Apache-2.0

package provider

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/gotempsh/terraform-provider-temps/internal/client"
)

var monitorPermissions = []string{"status_page:create", "status_page:read", "status_page:write", "status_page:delete", "projects:write"}

var (
	_ resource.Resource                = &monitorResource{}
	_ resource.ResourceWithImportState = &monitorResource{}
)

type monitorResource struct{ resourceBase }

func newMonitorResource() resource.Resource { return &monitorResource{} }

type monitorModel struct {
	ID                   types.String `tfsdk:"id"`
	ProjectID            types.Int64  `tfsdk:"project_id"`
	EnvironmentID        types.Int64  `tfsdk:"environment_id"`
	Name                 types.String `tfsdk:"name"`
	MonitorType          types.String `tfsdk:"monitor_type"`
	CheckPath            types.String `tfsdk:"check_path"`
	CheckIntervalSeconds types.Int64  `tfsdk:"check_interval_seconds"`
	AcceptedStatuses     types.List   `tfsdk:"accepted_statuses"`
	MonitorURL           types.String `tfsdk:"monitor_url"`
}

// statusPattern is the canonical form Temps stores a status pattern in: a
// code, a class or an inclusive range. Other spellings ("2XX", " 200") are
// accepted by the server but read back canonical, so they are refused here
// to avoid a permanent diff.
var statusPattern = regexp.MustCompile(`^(?:[1-5]xx|[1-5][0-9]{2}|[1-5][0-9]{2}-[1-5][0-9]{2})$`)

// checkPath mirrors the server's check_path validation so mistakes fail at plan time.
type checkPath struct{}

func (checkPath) Description(context.Context) string {
	return "must start with / and contain no query, fragment, scheme or userinfo"
}
func (v checkPath) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }
func (checkPath) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if !known(req.ConfigValue) {
		return
	}
	p := req.ConfigValue.ValueString()
	var problem string
	switch {
	case !strings.HasPrefix(p, "/"):
		problem = "must start with '/'"
	case strings.ContainsAny(p, "?#"):
		problem = "must not contain a query string or fragment"
	case strings.Contains(p, "@"):
		problem = "must not contain '@'"
	case strings.Contains(p, "://"):
		problem = "must be a path, not a URL"
	case len(p) > 2048:
		problem = "must be at most 2048 bytes"
	}
	if problem != "" {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid check_path", "check_path "+problem+", got "+req.ConfigValue.String()+".")
	}
}

func (r *monitorResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_monitor"
}

func (r *monitorResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	replaceStr := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	resp.Schema = schema.Schema{
		MarkdownDescription: "An uptime monitor that probes a project environment's URL. Show it on a `temps_status_page`.\n\n" +
			"`name`, `check_path`, `check_interval_seconds` and `accepted_statuses` change in place, keeping the monitor's ID and " +
			"uptime history (renaming and rescheduling in place need Temps v0.1.0-beta.63 or newer, `accepted_statuses` a Temps " +
			"server from 2026-12-03 on). Changing `environment_id` or `monitor_type` replaces the monitor.\n\n" +
			"Required API key permissions: " + permList(monitorPermissions) + ".",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{Computed: true, MarkdownDescription: "Numeric monitor ID.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"project_id": schema.Int64Attribute{Required: true, MarkdownDescription: "ID of the project.",
				PlanModifiers: []planmodifier.Int64{int64planmodifier.RequiresReplace()}},
			"environment_id": schema.Int64Attribute{Required: true, MarkdownDescription: "ID of the environment to probe; it must belong to `project_id`.",
				PlanModifiers: []planmodifier.Int64{int64planmodifier.RequiresReplace()}},
			"name": schema.StringAttribute{Required: true, MarkdownDescription: "Monitor name, 1 to 255 characters.",
				Validators: []validator.String{stringvalidator.LengthBetween(1, 255), notPadded{}}},
			"monitor_type": schema.StringAttribute{
				Optional: true, Computed: true, Default: stringdefault.StaticString("web"), PlanModifiers: replaceStr,
				MarkdownDescription: "`web` probes the environment URL (plus `check_path`); `health` probes `/health` unless `check_path` is set.",
				Validators:          []validator.String{stringvalidator.OneOf("web", "health")},
			},
			"check_path": schema.StringAttribute{
				Optional: true, Computed: true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
				MarkdownDescription: "Path to probe, for example `/healthz`.",
				Validators:          []validator.String{checkPath{}},
			},
			"check_interval_seconds": schema.Int64Attribute{
				Optional: true, Computed: true, Default: int64default.StaticInt64(60),
				MarkdownDescription: "Seconds between checks, at least 30 (the server raises lower values to 30, " +
					"so they are rejected here to avoid a permanent diff).",
				Validators: []validator.Int64{int64validator.Between(30, 86400)},
			},
			"accepted_statuses": schema.ListAttribute{
				Optional: true, Computed: true, ElementType: types.StringType,
				Default: listdefault.StaticValue(types.ListValueMust(types.StringType, nil)),
				MarkdownDescription: "Status codes that count as healthy: codes (`\"401\"`), classes (`\"2xx\"`) and inclusive " +
					"ranges (`\"200-299\"`), at most 10. Empty (the default) means any answer below 500. Needs a Temps server " +
					"from 2026-12-03 on; older servers fail the apply when it is set.",
				Validators: []validator.List{
					listvalidator.SizeAtMost(10), listvalidator.UniqueValues(),
					listvalidator.ValueStringsAre(stringvalidator.RegexMatches(statusPattern,
						"must be a status code (\"401\"), a lower-case class (\"2xx\") or a range (\"200-299\") between 100 and 599")),
				},
			},
			"monitor_url": schema.StringAttribute{Computed: true, MarkdownDescription: "Full URL being probed."},
		},
	}
}

func (m *monitorModel) fromAPI(mon *client.Monitor) {
	m.ID = types.StringValue(formatID(mon.ID))
	m.ProjectID = types.Int64Value(mon.ProjectID)
	m.EnvironmentID = types.Int64PointerValue(mon.EnvironmentID)
	m.Name = types.StringValue(mon.Name)
	m.MonitorType = types.StringValue(mon.MonitorType)
	m.CheckPath = types.StringPointerValue(mon.CheckPath)
	m.CheckIntervalSeconds = types.Int64Value(mon.CheckIntervalSeconds)
	m.MonitorURL = types.StringValue(mon.MonitorURL)
	accepted := []string{}
	if mon.AcceptedStatuses != nil {
		accepted = *mon.AcceptedStatuses
	}
	m.AcceptedStatuses = stringListValue(accepted)
}

// notPadded refuses leading or trailing spaces, which Temps trims.
type notPadded struct{}

func (notPadded) Description(context.Context) string {
	return "must not start or end with spaces"
}
func (v notPadded) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }
func (notPadded) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if known(req.ConfigValue) && strings.TrimSpace(req.ConfigValue.ValueString()) != req.ConfigValue.ValueString() {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid value",
			"Temps trims leading and trailing spaces, so "+req.ConfigValue.String()+" would never match what it stores.")
	}
}

// checkAccepted fails when accepted statuses were asked for and the server
// does not know the setting (Temps before 2026-12-03 ignores it).
func checkAccepted(mon *client.Monitor, want []string) error {
	if len(want) > 0 && mon.AcceptedStatuses == nil {
		return fmt.Errorf("this Temps server does not support accepted_statuses on monitors (it needs a server from 2026-12-03 on); remove the argument or upgrade Temps")
	}
	return nil
}

func (r *monitorResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan monitorModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	pid := plan.ProjectID.ValueInt64()
	accepted := stringsFromList(ctx, plan.AcceptedStatuses, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	m, err := r.client.CreateMonitor(ctx, pid, client.CreateMonitorRequest{
		Name: plan.Name.ValueString(), MonitorType: plan.MonitorType.ValueString(), EnvironmentID: plan.EnvironmentID.ValueInt64(),
		CheckPath: strPtr(plan.CheckPath), CheckIntervalSeconds: int64Ptr(plan.CheckIntervalSeconds), AcceptedStatuses: accepted,
	})
	if err != nil {
		addAPIError(&resp.Diagnostics, "Unable to create Temps monitor "+plan.Name.String()+" in project "+formatID(pid), err, monitorPermissions)
		return
	}
	if err := checkAccepted(m, accepted); err != nil {
		// Keep the monitor in state so the next apply does not create a second one.
		plan.fromAPI(m)
		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
		resp.Diagnostics.AddAttributeError(path.Root("accepted_statuses"), "Unsupported argument", err.Error())
		return
	}
	plan.fromAPI(m)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *monitorResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state monitorModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id, err := parseID(state.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Invalid temps_monitor ID", err.Error())
		return
	}
	m, err := r.client.GetMonitor(ctx, id)
	if client.IsNotFound(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		addAPIError(&resp.Diagnostics, "Unable to read Temps monitor "+formatID(id), err, monitorPermissions)
		return
	}
	state.fromAPI(m)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *monitorResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state monitorModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id, err := parseID(state.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Invalid temps_monitor ID", err.Error())
		return
	}
	// Send only what changed: a check_path sent unchanged would discard
	// probes in flight.
	var upd client.UpdateMonitorRequest
	if !plan.Name.Equal(state.Name) {
		upd.Name = strPtr(plan.Name)
	}
	if known(plan.CheckIntervalSeconds) && !plan.CheckIntervalSeconds.Equal(state.CheckIntervalSeconds) {
		upd.CheckIntervalSeconds = int64Ptr(plan.CheckIntervalSeconds)
	}
	if known(plan.CheckPath) && !plan.CheckPath.Equal(state.CheckPath) {
		upd.CheckPath = strPtr(plan.CheckPath)
	}
	var accepted []string
	if known(plan.AcceptedStatuses) && !plan.AcceptedStatuses.Equal(state.AcceptedStatuses) {
		accepted = stringsFromList(ctx, plan.AcceptedStatuses, &resp.Diagnostics)
		if accepted == nil {
			accepted = []string{} // an empty list restores the default
		}
		upd.AcceptedStatuses = &accepted
	}
	if resp.Diagnostics.HasError() {
		return
	}
	// Temps from 2026-12-03 fails a PATCH that changes the interval and the
	// accepted statuses together (both reset the next check time), so the
	// statuses go in a request of their own.
	first, second := upd, client.UpdateMonitorRequest{}
	if first.CheckIntervalSeconds != nil && first.AcceptedStatuses != nil {
		first.AcceptedStatuses, second.AcceptedStatuses = nil, upd.AcceptedStatuses
	}
	// v0.1.0-beta.62 requires check_path in every PATCH (and changes nothing
	// else): resend with the current path, so a rename or a new interval
	// reaches the "kept its name" error below instead of failing with a 422.
	patch := func(body client.UpdateMonitorRequest) (*client.Monitor, error) {
		m, err := r.client.UpdateMonitor(ctx, id, body)
		if client.NeedsCheckPath(err) && body.CheckPath == nil && known(state.CheckPath) {
			body.CheckPath = strPtr(state.CheckPath)
			m, err = r.client.UpdateMonitor(ctx, id, body)
		}
		return m, err
	}
	var m *client.Monitor
	if first == (client.UpdateMonitorRequest{}) {
		m, err = r.client.GetMonitor(ctx, id)
	} else {
		m, err = patch(first)
	}
	if client.NeedsCheckPath(err) {
		// A monitor without a path on v0.1.0-beta.62: nothing but a path
		// can change, and sending one would change what it probes.
		resp.Diagnostics.AddError("Temps did not apply the monitor change",
			fmt.Sprintf("Monitor %d has no check_path and this Temps server only changes a monitor's check_path in place. "+
				"Renaming and rescheduling need v0.1.0-beta.63 or newer and accepted_statuses a server from 2026-12-03 on. "+
				"Upgrade Temps, or replace the monitor with terraform apply -replace.", id))
		return
	}
	if err == nil && second != (client.UpdateMonitorRequest{}) {
		var after *client.Monitor
		if after, err = patch(second); err != nil {
			// Keep what the first request changed.
			state.fromAPI(m)
			resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
		}
		m = after
	}
	if err != nil {
		addAPIError(&resp.Diagnostics, "Unable to update Temps monitor "+formatID(id), err, monitorPermissions)
		return
	}
	// Servers older than v0.1.0-beta.63 ignore name and interval changes,
	// and servers before 2026-12-03 accepted statuses: say so instead of
	// leaving a diff that never converges.
	var ignored []string
	if upd.Name != nil && m.Name != *upd.Name {
		ignored = append(ignored, "name")
	}
	if upd.CheckIntervalSeconds != nil && m.CheckIntervalSeconds != *upd.CheckIntervalSeconds {
		ignored = append(ignored, "check_interval_seconds")
	}
	if upd.AcceptedStatuses != nil && (m.AcceptedStatuses == nil || !slices.Equal(*m.AcceptedStatuses, accepted)) {
		ignored = append(ignored, "accepted_statuses")
	}
	if len(ignored) > 0 {
		state.fromAPI(m)
		resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
		resp.Diagnostics.AddError("Temps did not apply the monitor change",
			fmt.Sprintf("Monitor %d kept its %s: this Temps server cannot change it in place. Renaming and rescheduling need "+
				"v0.1.0-beta.63 or newer and accepted_statuses a server from 2026-12-03 on. Upgrade Temps, or replace the monitor "+
				"with terraform apply -replace.", id, strings.Join(ignored, " and ")))
		return
	}
	plan.fromAPI(m)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *monitorResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state monitorModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id, err := parseID(state.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Invalid temps_monitor ID", err.Error())
		return
	}
	if err := r.client.DeleteMonitor(ctx, id); err != nil && !client.IsNotFound(err) {
		addAPIError(&resp.Diagnostics, "Unable to delete Temps monitor "+formatID(id), err, monitorPermissions)
	}
}

func (r *monitorResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if _, err := parseID(req.ID); err != nil {
		resp.Diagnostics.AddError("Invalid import ID", err.Error())
		return
	}
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}
