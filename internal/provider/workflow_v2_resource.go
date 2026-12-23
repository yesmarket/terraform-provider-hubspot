// Copyright (c) terraform-provider-hubspot authors
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/revosai/terraform-provider-hubspot/internal/client"
)

var (
	_ resource.Resource                = &workflowV2Resource{}
	_ resource.ResourceWithConfigure   = &workflowV2Resource{}
	_ resource.ResourceWithImportState = &workflowV2Resource{}
)

const workflowsV2Path = "automation/workflows/2027-03-beta/workflows"

// Publishing is asynchronous; it normally completes within a few seconds.
const (
	publishPollInterval = time.Second
	publishTimeout      = 2 * time.Minute
)

// workflowV2ManagedFields are owned by typed attributes or by the server and
// are kept out of definition_json.
var workflowV2ManagedFields = []string{
	"id", "name", "published", "revisionNumber", "createdAt", "updatedAt",
	"archived", "archivedAt", "nextAvailableActionId",
}

type workflowV2Resource struct {
	client *client.Client
}

// NewWorkflowV2Resource returns the hubspot_workflow_v2 resource.
func NewWorkflowV2Resource() resource.Resource { return &workflowV2Resource{} }

type workflowV2Model struct {
	ID             types.String        `tfsdk:"id"`
	Name           types.String        `tfsdk:"name"`
	Enabled        types.Bool          `tfsdk:"enabled"`
	RevisionNumber types.Int64         `tfsdk:"revision_number"`
	DefinitionJSON definitionJSONValue `tfsdk:"definition_json"`
}

func (r *workflowV2Resource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_workflow_v2"
}

func (r *workflowV2Resource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Manages a workflow via the Automation Workflows API " +
			"(`/automation/workflows/2027-03-beta/workflows`), used by HubSpot's new workflow builder. " +
			"Requires the `workflows.read`, `workflows.write` and `workflows.publish` scopes " +
			"(`workflows.all.*` in some portals), plus `workflows.delete` to destroy.\n\n" +
			"**The API is a public beta**, so the definition is raw JSON.\n\n" +
			"Updates are full replacements. HubSpot does not reject a stale revision, so edits made in the " +
			"HubSpot UI are overwritten. Updating a published workflow changes it live. Destroying a workflow " +
			"unpublishes and archives it.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The workflow's ID.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Workflow name.",
			},
			"enabled": schema.BoolAttribute{
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(false),
				MarkdownDescription: "Whether the workflow is published. Defaults to `false`.",
			},
			"revision_number": schema.Int64Attribute{
				Computed:            true,
				MarkdownDescription: "The workflow's current revision, advanced by HubSpot on every write.",
			},
			"definition_json": schema.StringAttribute{
				CustomType: definitionJSONType{},
				Required:   true,
				MarkdownDescription: "The definition as JSON: `triggerCriteria`, `startActionId`, `actions`, " +
					"and optionally `actionConfigurations` (custom code) and `description`. Compared " +
					"semantically; the order of `actions` is not significant.",
			},
		},
	}
}

func (r *workflowV2Resource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	c, ok := clientFromProviderData(req.ProviderData)
	if !ok {
		resp.Diagnostics.AddError("Unexpected resource Configure type",
			fmt.Sprintf("Expected *client.Client, got %T. This is a bug in the provider.", req.ProviderData))
		return
	}
	r.client = c
}

type workflowV2Wire struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Published      bool   `json:"published"`
	Archived       bool   `json:"archived"`
	RevisionNumber int64  `json:"revisionNumber"`
}

func decodeWorkflowV2(raw map[string]any) (workflowV2Wire, error) {
	var wire workflowV2Wire
	buf, err := json.Marshal(raw)
	if err != nil {
		return wire, err
	}
	err = json.Unmarshal(buf, &wire)
	return wire, err
}

func workflowV2Body(m workflowV2Model) (map[string]any, error) {
	var body map[string]any
	if err := json.Unmarshal([]byte(m.DefinitionJSON.ValueString()), &body); err != nil {
		return nil, fmt.Errorf("definition_json is not a JSON object: %w", err)
	}
	body["name"] = m.Name.ValueString()
	return body, nil
}

func (r *workflowV2Resource) get(ctx context.Context, id string) (map[string]any, workflowV2Wire, error) {
	var raw map[string]any
	if err := r.client.Get(ctx, workflowsV2Path+"/"+url.PathEscape(id), nil, &raw); err != nil {
		return nil, workflowV2Wire{}, err
	}
	wire, err := decodeWorkflowV2(raw)
	return raw, wire, err
}

// setPublished publishes or unpublishes and waits for HubSpot to finish.
func (r *workflowV2Resource) setPublished(ctx context.Context, id string, publish bool) error {
	request, want := "UNPUBLISH", "UNPUBLISHED"
	if publish {
		request, want = "PUBLISH", "PUBLISHED"
	}
	var task struct {
		ID string `json:"id"`
	}
	body := map[string]any{"flowId": id, "requestType": request, "enrollExisting": false}
	if err := r.client.Post(ctx, workflowsV2Path+"/publish/async", body, &task); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, publishTimeout)
	defer cancel()
	for {
		var status struct {
			Status string `json:"status"`
			Result string `json:"result"`
		}
		p := workflowsV2Path + "/publish/async/tasks/" + url.PathEscape(task.ID) + "/status"
		if err := r.client.Get(ctx, p, nil, &status); err != nil {
			return err
		}
		if status.Status != "PROCESSING" {
			if status.Result != want {
				return fmt.Errorf("%s finished with result %q", request, status.Result)
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s did not finish: %w", request, ctx.Err())
		case <-time.After(publishPollInterval):
		}
	}
}

func (r *workflowV2Resource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan workflowV2Model
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	body, err := workflowV2Body(plan)
	if err != nil {
		resp.Diagnostics.AddAttributeError(path.Root("definition_json"), "Invalid definition JSON", err.Error())
		return
	}
	var out map[string]any
	if err := r.client.Post(ctx, workflowsV2Path, body, &out); err != nil {
		resp.Diagnostics.AddError("Unable to create HubSpot workflow", err.Error())
		return
	}
	wire, err := decodeWorkflowV2(out)
	if err != nil {
		resp.Diagnostics.AddError("Unable to decode HubSpot workflow create response", err.Error())
		return
	}

	publish := plan.Enabled.ValueBool()
	plan.ID = types.StringValue(wire.ID)
	plan.RevisionNumber = types.Int64Value(wire.RevisionNumber)
	plan.Enabled = types.BoolValue(false)
	// Record the workflow before publishing so a failure never orphans it.
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	if !publish || resp.Diagnostics.HasError() {
		return
	}
	if err := r.setPublished(ctx, wire.ID, true); err != nil {
		resp.Diagnostics.AddError("Unable to publish HubSpot workflow",
			fmt.Sprintf("Workflow %s was created but not published: %s", wire.ID, err))
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("enabled"), true)...)
}

func (r *workflowV2Resource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state workflowV2Model
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	raw, wire, err := r.get(ctx, state.ID.ValueString())
	if client.IsNotFound(err) || (err == nil && wire.Archived) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Unable to read HubSpot workflow", err.Error())
		return
	}
	rest := maps.Clone(raw)
	maps.DeleteFunc(rest, func(k string, _ any) bool { return slices.Contains(workflowV2ManagedFields, k) })
	buf, err := json.Marshal(rest)
	if err != nil {
		resp.Diagnostics.AddError("Unable to decode HubSpot workflow", err.Error())
		return
	}
	state.Name = types.StringValue(wire.Name)
	state.Enabled = types.BoolValue(wire.Published)
	state.RevisionNumber = types.Int64Value(wire.RevisionNumber)
	state.DefinitionJSON = definitionJSONValue{StringValue: types.StringValue(string(buf))}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *workflowV2Resource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state workflowV2Model
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id := state.ID.ValueString()
	_, current, err := r.get(ctx, id)
	if err != nil {
		resp.Diagnostics.AddError("Unable to read HubSpot workflow before update", err.Error())
		return
	}
	body, err := workflowV2Body(plan)
	if err != nil {
		resp.Diagnostics.AddAttributeError(path.Root("definition_json"), "Invalid definition JSON", err.Error())
		return
	}
	body["revisionNumber"] = current.RevisionNumber
	body["archived"] = false
	var out map[string]any
	if err := r.client.Put(ctx, workflowsV2Path+"/"+url.PathEscape(id), body, &out); err != nil {
		resp.Diagnostics.AddError("Unable to update HubSpot workflow", err.Error())
		return
	}
	wire, err := decodeWorkflowV2(out)
	if err != nil {
		resp.Diagnostics.AddError("Unable to decode HubSpot workflow update response", err.Error())
		return
	}
	publish := plan.Enabled.ValueBool()
	plan.ID = state.ID
	plan.RevisionNumber = types.Int64Value(wire.RevisionNumber)
	plan.Enabled = types.BoolValue(wire.Published)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	// Publish again even if already published, so the new definition is live.
	if resp.Diagnostics.HasError() || (!publish && !wire.Published) {
		return
	}
	if err := r.setPublished(ctx, id, publish); err != nil {
		resp.Diagnostics.AddError("Unable to publish or unpublish HubSpot workflow",
			fmt.Sprintf("Workflow %s was updated, but: %s", id, err))
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("enabled"), publish)...)
}

func (r *workflowV2Resource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state workflowV2Model
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id := state.ID.ValueString()
	raw, wire, err := r.get(ctx, id)
	if client.IsNotFound(err) || (err == nil && wire.Archived) {
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Unable to read HubSpot workflow before deleting", err.Error())
		return
	}
	if wire.Published {
		if err := r.setPublished(ctx, id, false); err != nil {
			resp.Diagnostics.AddError("Unable to unpublish HubSpot workflow before deleting", err.Error())
			return
		}
		if raw, _, err = r.get(ctx, id); err != nil {
			resp.Diagnostics.AddError("Unable to read HubSpot workflow before deleting", err.Error())
			return
		}
	}
	// The API has no DELETE: a workflow is removed by archiving it.
	raw["archived"] = true
	if err := r.client.Put(ctx, workflowsV2Path+"/"+url.PathEscape(id), raw, nil); err != nil {
		detail := err.Error()
		var apiErr *client.APIError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusForbidden {
			detail += "\n\nArchiving needs the workflows delete scope (workflows.delete or workflows.all.delete). " +
				"Add it, or run `terraform state rm` to leave the workflow in HubSpot. A published workflow has " +
				"already been unpublished."
		}
		resp.Diagnostics.AddError("Unable to delete HubSpot workflow", detail)
	}
}

func (r *workflowV2Resource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}
