package launchdarkly

import (
	"context"
	"fmt"
	"log"
	"sort"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	ldapi "github.com/launchdarkly/api-client-go/v27"
)

var (
	_ resource.Resource                   = &ProjectResource{}
	_ resource.ResourceWithImportState    = &ProjectResource{}
	_ resource.ResourceWithModifyPlan     = &ProjectResource{}
	_ resource.ResourceWithUpgradeState   = &ProjectResource{}
	_ resource.ResourceWithValidateConfig = &ProjectResource{}
)

type ProjectResource struct {
	client *Client
}

type ProjectResourceModel struct {
	ID                                   types.String `tfsdk:"id"`
	Key                                  types.String `tfsdk:"key"`
	Name                                 types.String `tfsdk:"name"`
	DefaultClientSideAvailability        types.Object `tfsdk:"default_client_side_availability"`
	Tags                                 types.Set    `tfsdk:"tags"`
	Environments                         types.Map    `tfsdk:"environments"`
	RequireViewAssociationForNewFlags    types.Bool   `tfsdk:"require_view_association_for_new_flags"`
	RequireViewAssociationForNewSegments types.Bool   `tfsdk:"require_view_association_for_new_segments"`
}

// projectCSAAttrTypes describes the inner attribute set of the
// default_client_side_availability block.
var projectCSAAttrTypes = map[string]attr.Type{
	USING_ENVIRONMENT_ID: types.BoolType,
	USING_MOBILE_KEY:     types.BoolType,
}

func NewProjectResource() resource.Resource {
	return &ProjectResource{}
}

func (r *ProjectResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project"
}

func (r *ProjectResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Version: 1,
		Description: `Provides a LaunchDarkly project resource.

This resource allows you to create and manage projects within your LaunchDarkly organization.`,
		Attributes: projectSchemaAttributes(),
	}
}

func projectSchemaAttributes() map[string]schema.Attribute {
	return map[string]schema.Attribute{
		"id": schema.StringAttribute{
			Computed:      true,
			PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
		},
		KEY: schema.StringAttribute{
			Required:      true,
			Description:   addForceNewDescription("The project's unique key.", true),
			Validators:    []validator.String{keyAndLengthValidator(1, 100)},
			PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
		},
		NAME: schema.StringAttribute{
			Required:    true,
			Description: "The project's name.",
		},
		TAGS: schema.SetAttribute{
			Optional:    true,
			ElementType: types.StringType,
			Validators:  []validator.Set{setvalidator.ValueStringsAre(tagValidator())},
			Description: "Tags associated with your resource.",
		},
		REQUIRE_VIEW_ASSOCIATION_FOR_NEW_FLAGS: schema.BoolAttribute{
			Optional:    true,
			Computed:    true,
			Default:     booldefault.StaticBool(false),
			Description: "Whether new flags created in this project must be associated with at least one view.",
		},
		REQUIRE_VIEW_ASSOCIATION_FOR_NEW_SEGMENTS: schema.BoolAttribute{
			Optional:    true,
			Computed:    true,
			Default:     booldefault.StaticBool(false),
			Description: "Whether new segments created in this project must be associated with at least one view.",
		},
		DEFAULT_CLIENT_SIDE_AVAILABILITY: schema.SingleNestedAttribute{
			Optional:    true,
			Description: "Which client-side SDKs can use new flags by default.",
			Attributes: map[string]schema.Attribute{
				USING_ENVIRONMENT_ID: schema.BoolAttribute{Required: true},
				USING_MOBILE_KEY:     schema.BoolAttribute{Required: true},
			},
		},
		ENVIRONMENTS: projectEnvironmentsAttribute(),
	}
}

// approvalSettingsMatchesAPIDefaults reports true if an
// approval_settings item carries the field values the LD API auto-fills
// for an environment whose approvals have never been configured. The
// v2.29 SDKv2 provider persisted these defaults in state even when the
// user never wrote them, so the upgrader uses this heuristic to drop
// them in favour of null. Users who explicitly wrote the same defaults
// will see a one-time plan churn.
func approvalSettingsMatchesAPIDefaults(item approvalSettingsModel) bool {
	if item.Required.IsNull() || item.Required.ValueBool() {
		return false
	}
	if item.CanReviewOwnRequest.IsNull() || item.CanReviewOwnRequest.ValueBool() {
		return false
	}
	if item.MinNumApprovals.IsNull() || item.MinNumApprovals.ValueInt64() != 1 {
		return false
	}
	if item.CanApplyDeclinedChanges.IsNull() || !item.CanApplyDeclinedChanges.ValueBool() {
		return false
	}
	if !item.RequiredApprovalTags.IsNull() && len(item.RequiredApprovalTags.Elements()) > 0 {
		return false
	}
	if item.ServiceKind.IsNull() || item.ServiceKind.ValueString() != "launchdarkly" {
		return false
	}
	if !item.ServiceConfig.IsNull() && len(item.ServiceConfig.Elements()) > 0 {
		return false
	}
	if item.AutoApplyApprovedChanges.IsNull() || item.AutoApplyApprovedChanges.ValueBool() {
		return false
	}
	return true
}

func (r *ProjectResource) UpgradeState(_ context.Context) map[int64]resource.StateUpgrader {
	priorSchema := schema.Schema{Attributes: projectSchemaAttributesV0()}
	return map[int64]resource.StateUpgrader{
		0: {
			PriorSchema: &priorSchema,
			StateUpgrader: func(ctx context.Context, req resource.UpgradeStateRequest, resp *resource.UpgradeStateResponse) {
				var prior ProjectResourceModelV0
				resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
				if resp.Diagnostics.HasError() {
					return
				}
				// v0 (SDKv2) stored default_client_side_availability as a
				// block (single-element list). v3 models it as a single
				// object — project the prior list accordingly.
				priorDCSA, d := csaObjectFromV0List(ctx, prior.DefaultClientSideAvailability, projectCSAAttrTypes)
				resp.Diagnostics.Append(d...)
				if resp.Diagnostics.HasError() {
					return
				}
				data := ProjectResourceModel{
					ID:                                   prior.ID,
					Key:                                  prior.Key,
					Name:                                 prior.Name,
					DefaultClientSideAvailability:        priorDCSA,
					Tags:                                 prior.Tags,
					RequireViewAssociationForNewFlags:    prior.RequireViewAssociationForNewFlags,
					RequireViewAssociationForNewSegments: prior.RequireViewAssociationForNewSegments,
				}
				// IIS->DCSA migration: when prior state set include_in_snippet
				// and left default_client_side_availability empty, materialize
				// DCSA so the resource still controls the project default.
				// using_mobile_key was always implicitly true in v2 (see the
				// pre-removal Update patch that hardcoded UsingMobileKey: true).
				// When both were populated, drop IIS in favor of DCSA.
				dcsaEmpty := data.DefaultClientSideAvailability.IsNull() || data.DefaultClientSideAvailability.IsUnknown()
				iisSet := !prior.IncludeInSnippet.IsNull() && !prior.IncludeInSnippet.IsUnknown()
				if dcsaEmpty && iisSet {
					obj, d := types.ObjectValue(projectCSAAttrTypes, map[string]attr.Value{
						USING_ENVIRONMENT_ID: types.BoolValue(prior.IncludeInSnippet.ValueBool()),
						USING_MOBILE_KEY:     types.BoolValue(true),
					})
					resp.Diagnostics.Append(d...)
					data.DefaultClientSideAvailability = obj
				} else if featureFlagCSAMatchesAPIShape(ctx, data.DefaultClientSideAvailability) {
					// default_client_side_availability that matches LD account
					// defaults → null. Reuse the feature_flag helper since the
					// inner shape is identical.
					data.DefaultClientSideAvailability = types.ObjectNull(projectCSAAttrTypes)
				}
				// v0 stored environments as a positional list with the env key
				// nested in each element. v3 keys a map by env key. Convert
				// here, dropping each per-env approval_settings that matches the
				// API defaults the v2.29 SDKv2 provider persisted verbatim.
				envMap, d := environmentsMapFromV0List(ctx, prior.Environments)
				resp.Diagnostics.Append(d...)
				if resp.Diagnostics.HasError() {
					return
				}
				data.Environments = envMap
				resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
			},
		},
	}
}

func (r *ProjectResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = configureResourceClient(req, resp)
}

// ModifyPlan does two things:
//
//  1. Warns when a managed environment is being removed (or renamed, which is
//     a remove + add), since deleting an environment is irreversible.
//  2. Fixes environments-level sensitive Unknowns: nested-attribute schemas
//     synthesize "" for inner Computed fields (api_key/mobile_key/
//     client_side_id) once the user supplies the required ones, and Apply
//     then replaces "" with the real secret, tripping the plan-vs-apply
//     consistency check (see [[feedback-nested-attr-computed-sensitive]]).
//     Mark those fields Unknown when there's no prior state entry for the key.
func (r *ProjectResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return
	}
	if r.client == nil {
		return
	}
	var plan ProjectResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	var state ProjectResourceModel
	stateAbsent := req.State.Raw.IsNull()
	if !stateAbsent {
		resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
		if resp.Diagnostics.HasError() {
			return
		}
		// Warn loudly when a managed environment is being removed. Because
		// environments is authoritative, any key in state but absent from the
		// plan is deleted on apply — which destroys the environment along with
		// its SDK/mobile/client-side keys and all of its flag targeting.
		// Renaming an environment's key shows up here too (old key removed,
		// new key added). This is a warning, not an error: apply is the gate
		// (see [[feedback-prereq-destroy-plantime-warning]]).
		if removed := removedEnvKeys(plan.Environments, state.Environments); len(removed) > 0 {
			resp.Diagnostics.AddAttributeWarning(
				path.Root(ENVIRONMENTS),
				"environment(s) will be deleted",
				fmt.Sprintf("The following environment(s) will be deleted from project %q, including their SDK/mobile/client-side keys and all flag targeting — this is irreversible: %s.\n\nIf you are renaming an environment, note that changing the map key deletes the old environment and creates a new one. To manage these environments outside Terraform instead, add `lifecycle { ignore_changes = [environments] }`.", plan.Key.ValueString(), strings.Join(removed, ", ")),
			)
		}
	}

	envs, diags := markEnvSecretsUnknown(ctx, plan.Environments, state.Environments)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	plan.Environments = envs

	resp.Diagnostics.Append(resp.Plan.Set(ctx, &plan)...)
}

// removedEnvKeys returns the env keys present in stateMap but absent from
// planMap — the environments an apply would delete — in sorted order.
func removedEnvKeys(planMap, stateMap types.Map) []string {
	if stateMap.IsNull() || stateMap.IsUnknown() {
		return nil
	}
	planKeys := map[string]bool{}
	if !planMap.IsNull() && !planMap.IsUnknown() {
		for k := range planMap.Elements() {
			planKeys[k] = true
		}
	}
	var removed []string
	for k := range stateMap.Elements() {
		if !planKeys[k] {
			removed = append(removed, k)
		}
	}
	sort.Strings(removed)
	return removed
}

// ValidateConfig enforces that each environment's `key` (when set) equals its
// map key. The map key is the authoritative identity; a per-attribute
// validator can't see its own map key, so the cross-check lives here.
func (r *ProjectResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var config ProjectResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if config.Environments.IsNull() || config.Environments.IsUnknown() {
		return
	}
	models, diags := environmentModelsFromMap(ctx, config.Environments)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	for mapKey, env := range models {
		if env.Key.IsNull() || env.Key.IsUnknown() {
			continue
		}
		if env.Key.ValueString() != mapKey {
			resp.Diagnostics.AddAttributeError(
				path.Root(ENVIRONMENTS).AtMapKey(mapKey).AtName(KEY),
				"environment key must match its map key",
				fmt.Sprintf("environment %q sets key = %q; the nested `key` must equal the map key (or be omitted). The map key is the environment's identity.", mapKey, env.Key.ValueString()),
			)
		}
	}
}

// markEnvSecretsUnknown rewrites plan.Environments so api_key /
// mobile_key / client_side_id reflect the right env for each key. The
// framework synthesizes "" for the inner Computed sensitive fields once
// the user supplies the required attributes; Apply then replaces "" with
// the real secret, tripping the plan-vs-apply consistency check for new
// envs (see [[feedback-nested-attr-computed-sensitive]]).
//
// Because environments is now a map keyed by env key, matching is by map
// key directly: for each plan env, if state has the same key reuse its
// sensitive values; otherwise mark them Unknown so Apply can fill them in.
//
// When an env sets exclude_keys_from_state = true, api_key and mobile_key
// are planned as null because Apply always stores null for them. When the
// opt-in is turned back off, the state holds null for those keys, so they
// are marked Unknown rather than reused. When the flag itself is unknown at
// plan time, api_key and mobile_key are marked Unknown too.
func markEnvSecretsUnknown(_ context.Context, planMap, stateMap types.Map) (types.Map, diag.Diagnostics) {
	var diags diag.Diagnostics
	if planMap.IsNull() || planMap.IsUnknown() {
		return planMap, diags
	}
	planEls := planMap.Elements()
	if len(planEls) == 0 {
		return planMap, diags
	}

	type envSecrets struct{ api, mobile, csid attr.Value }
	stateByKey := make(map[string]envSecrets)
	if !stateMap.IsNull() && !stateMap.IsUnknown() {
		for key, el := range stateMap.Elements() {
			obj, ok := el.(basetypes.ObjectValue)
			if !ok {
				continue
			}
			a := obj.Attributes()
			stateByKey[key] = envSecrets{
				api:    a[API_KEY],
				mobile: a[MOBILE_KEY],
				csid:   a[CLIENT_SIDE_ID],
			}
		}
	}

	// secretOrUnknown reuses a known, non-null state value, and otherwise
	// defers to Apply.
	secretOrUnknown := func(v attr.Value, ok bool) attr.Value {
		if !ok || v == nil || v.IsNull() || v.IsUnknown() {
			return types.StringUnknown()
		}
		return v
	}

	out := make(map[string]attr.Value, len(planEls))
	for key, el := range planEls {
		obj, ok := el.(basetypes.ObjectValue)
		if !ok {
			out[key] = el
			continue
		}
		attrs := obj.Attributes()
		// Pin the Optional+Computed `key` to the map key. The schema otherwise
		// synthesizes "" for a new env's omitted key, which Apply replaces with
		// the real key — an inconsistency the framework reports as "sensitive"
		// because the env object contains sensitive members.
		attrs[KEY] = types.StringValue(key)
		secrets, inState := stateByKey[key]
		exclude, _ := attrs[EXCLUDE_KEYS_FROM_STATE].(basetypes.BoolValue)
		switch {
		case exclude.IsUnknown():
			// The flag is only known at apply, which may store either null
			// or the key, so neither can be planned from state.
			attrs[API_KEY] = types.StringUnknown()
			attrs[MOBILE_KEY] = types.StringUnknown()
		case excludeKeysFromStateEnabled(exclude):
			attrs[API_KEY] = types.StringNull()
			attrs[MOBILE_KEY] = types.StringNull()
		default:
			attrs[API_KEY] = secretOrUnknown(secrets.api, inState)
			attrs[MOBILE_KEY] = secretOrUnknown(secrets.mobile, inState)
		}
		attrs[CLIENT_SIDE_ID] = secretOrUnknown(secrets.csid, inState)
		newObj, d := types.ObjectValue(environmentAttrTypes, attrs)
		diags.Append(d...)
		out[key] = newObj
	}
	newMap, d := types.MapValue(environmentObjectType, out)
	diags.Append(d...)
	return newMap, diags
}

// projectCSAValueFromAPI emits the CSA attribute matching the prior
// state shape: if prior was null, keep null so terraform doesn't see a
// populated state for a null plan; if prior was populated, emit the
// API's current values.
func projectCSAValueFromAPI(_ context.Context, csa *ldapi.ClientSideAvailability, prior basetypes.ObjectValue) (basetypes.ObjectValue, diag.Diagnostics) {
	priorEmpty := prior.IsNull() || prior.IsUnknown()
	if priorEmpty || csa == nil {
		return types.ObjectNull(projectCSAAttrTypes), nil
	}
	usingEnv := false
	if csa.UsingEnvironmentId != nil {
		usingEnv = *csa.UsingEnvironmentId
	}
	usingMobile := false
	if csa.UsingMobileKey != nil {
		usingMobile = *csa.UsingMobileKey
	}
	obj, diags := types.ObjectValue(projectCSAAttrTypes, map[string]attr.Value{
		USING_ENVIRONMENT_ID: types.BoolValue(usingEnv),
		USING_MOBILE_KEY:     types.BoolValue(usingMobile),
	})
	return obj, diags
}

func (r *ProjectResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan ProjectResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	projectKey := plan.Key.ValueString()

	body, diags := projectPostFromPlan(ctx, plan)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	err := r.client.withConcurrency(r.client.ctx, func() error {
		_, _, e := r.client.ld.ProjectsApi.PostProject(r.client.ctx).ProjectPost(body).Execute()
		return e
	})
	if err != nil {
		if !isTimeoutError(err) {
			resp.Diagnostics.AddError(fmt.Sprintf("failed to create project with name %s and projectKey %s: %s", plan.Name.ValueString(), projectKey, handleLdapiErr(err).Error()), "")
			return
		}
		log.Printf("[DEBUG] Network timeout when creating project %q. This can happen with 20+ environments. Apply usually still succeeds.\n", projectKey)
	}

	if d, _ := r.applyProjectUpdates(ctx, projectKey, plan, ProjectResourceModel{}, true); d.HasError() {
		resp.Diagnostics.Append(d...)
		r.readIntoModel(ctx, projectKey, &plan, &resp.Diagnostics)
		plan.ID = types.StringValue(projectKey)
		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
		return
	}
	r.readIntoModel(ctx, projectKey, &plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	plan.ID = types.StringValue(projectKey)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *ProjectResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var data ProjectResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}
	r.readIntoModel(ctx, data.Key.ValueString(), &data, &resp.Diagnostics)
	if data.ID.IsNull() {
		resp.State.RemoveResource(ctx)
		return
	}
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *ProjectResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state ProjectResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	projectKey := plan.Key.ValueString()

	plannedEnvironments := plan.Environments
	d, staleEnvKeys := r.applyProjectUpdates(ctx, projectKey, plan, state, false)
	resp.Diagnostics.Append(d...)
	if d.HasError() {
		return
	}
	r.readIntoModel(ctx, projectKey, &plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	// Environments skipped as deleted outside this resource are not in the read-back map. Keep their planned
	// elements so the new state matches the plan; the next refresh drops them.
	envs, d := keepPlannedEnvironments(ctx, plan.Environments, plannedEnvironments, state.Environments, staleEnvKeys)
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}
	plan.Environments = envs
	plan.ID = types.StringValue(projectKey)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *ProjectResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var data ProjectResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}
	err := r.client.withConcurrency(r.client.ctx, func() error {
		_, e := r.client.ld.ProjectsApi.DeleteProject(r.client.ctx, data.Key.ValueString()).Execute()
		return e
	})
	if err != nil && !isTimeoutError(err) {
		resp.Diagnostics.AddError(fmt.Sprintf("failed to delete project with key %q: %s", data.Key.ValueString(), handleLdapiErr(err).Error()), "")
	}
}

func (r *ProjectResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root(KEY), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
}

func viewAssociationSettingNeedsPatch(plan, state types.Bool, isCreate bool) bool {
	if isCreate {
		return plan.ValueBool()
	}
	return !plan.Equal(state)
}

// applyProjectUpdates issues the project-attribute patch (Update only),
// the view-association patch and the nested-environment reconciliation
// that follow PostProject. Used by both Create (state empty) and Update
// paths. It also returns the keys of planned environments it skipped because
// they are in prior state but no longer exist in LaunchDarkly (see
// isProjectEnvironmentDeletedOutsideResource).
func (r *ProjectResource) applyProjectUpdates(ctx context.Context, projectKey string, plan, state ProjectResourceModel, isCreate bool) (diag.Diagnostics, []string) {
	var diags diag.Diagnostics
	var staleEnvKeys []string

	// name, tags and default_client_side_availability ride on the POST body
	// at create time (see projectPostFromPlan), so they are only PATCHed on
	// Update. A PATCH is authorized against the project as it currently is,
	// so patching tags onto a project that was created without them is
	// denied by any policy that scopes project access by tag.
	if !isCreate {
		diags.Append(r.patchProjectAttributes(ctx, projectKey, plan, state)...)
		if diags.HasError() {
			return diags, staleEnvKeys
		}
	}

	// View association settings — handled separately via raw HTTP since not in the official API client.
	// Create skips the API-default false values; those paths 400 on accounts without Views.
	flagsChanged := viewAssociationSettingNeedsPatch(plan.RequireViewAssociationForNewFlags, state.RequireViewAssociationForNewFlags, isCreate)
	segmentsChanged := viewAssociationSettingNeedsPatch(plan.RequireViewAssociationForNewSegments, state.RequireViewAssociationForNewSegments, isCreate)
	if flagsChanged || segmentsChanged {
		if err := patchProjectViewSettings(ctx, r.client, projectKey,
			plan.RequireViewAssociationForNewFlags.ValueBool(),
			plan.RequireViewAssociationForNewSegments.ValueBool(),
			flagsChanged, segmentsChanged); err != nil {
			detail := ""
			if isCreate {
				detail = fmt.Sprintf("The project %q was created and has been written to state (Terraform marks it tainted). "+
					"A 400 naming a non-existent /requireViewAssociationForNew* path means this account does not have the Views entitlement. "+
					"Remove require_view_association_for_new_flags / require_view_association_for_new_segments from the configuration, "+
					"then run `terraform untaint` on the resource to keep the project (or let the next apply replace it).", projectKey)
			}
			diags.AddError(fmt.Sprintf("failed to update view association settings for project %q: %s", projectKey, err.Error()), detail)
			return diags, staleEnvKeys
		}
	}

	// Environment reconciliation. environments is an authoritative map keyed
	// by env key: the plan's keys are the project's complete env set, so any
	// state env absent from the plan is deleted. New envs are created BEFORE
	// removed envs are deleted — LaunchDarkly rejects deleting a project's
	// last environment, so a rename (remove + add) must go 1->2->1, never
	// through 0.
	//
	// Defensive guard: a null/unknown plan value means environments is not
	// concrete (e.g. still being computed) — NOT "delete every environment".
	// Skip reconciliation entirely in that case rather than risk deleting all
	// environments off a non-concrete plan. Note that ignore_changes does NOT
	// land here: Terraform plans the prior state value, which is concrete.
	if plan.Environments.IsNull() || plan.Environments.IsUnknown() {
		return diags, staleEnvKeys
	}

	planEnvs, d := environmentModelsFromMap(ctx, plan.Environments)
	diags.Append(d...)
	if diags.HasError() {
		return diags, staleEnvKeys
	}
	stateEnvs := map[string]environmentModel{}
	if !isCreate {
		stateEnvs, d = environmentModelsFromMap(ctx, state.Environments)
		diags.Append(d...)
		if diags.HasError() {
			return diags, staleEnvKeys
		}
		if stateEnvs == nil {
			stateEnvs = map[string]environmentModel{}
		}
	}

	project, _, err := getFullProject(r.client, projectKey)
	if err != nil {
		diags.AddError(fmt.Sprintf("failed to load project %q before updating environments: %s", projectKey, handleLdapiErr(err).Error()), "")
		return diags, staleEnvKeys
	}

	// Pass 1: create missing + patch existing (create-before-delete ordering).
	desired := map[string]bool{}
	for _, envKey := range sortedEnvKeys(planEnvs) {
		env := planEnvs[envKey]
		desired[envKey] = true
		// On Create every planned environment rode on the project POST; on
		// Update a missing one is POSTed here. Either POST body carries the
		// environment's full configurable shape, so a freshly posted
		// environment only needs approval_settings applied via PATCH.
		freshlyPosted := isCreate
		priorEnv, inPriorState := stateEnvs[envKey]
		unchanged := inPriorState && environmentUnchangedFromPriorState(priorEnv, env)
		existsLive := environmentExistsInProject(*project, envKey)
		if isProjectEnvironmentDeletedOutsideResource(existsLive, unchanged) {
			staleEnvKeys = append(staleEnvKeys, envKey)
			diags.AddWarning(
				fmt.Sprintf("Environment %q of project %q no longer exists and was not re-created", envKey, projectKey),
				"The environment is in this project's prior state but LaunchDarkly no longer returns it, so it was deleted outside this resource "+
					"(for example by destroying a launchdarkly_environment resource in the same apply). It stays in state until the next refresh removes it. "+
					"If the configuration still declares it in environments and environments are not in ignore_changes, the next plan will show it being created.",
			)
			continue
		}
		if !existsLive {
			envPost, d := environmentPostFromModel(ctx, envKey, env)
			diags.Append(d...)
			if diags.HasError() {
				return diags, staleEnvKeys
			}
			err := r.client.withConcurrency(r.client.ctx, func() error {
				_, _, e := r.client.ld.EnvironmentsApi.PostEnvironment(r.client.ctx, projectKey).EnvironmentPost(envPost).Execute()
				return e
			})
			if err != nil {
				diags.AddError(fmt.Sprintf("failed to create environment %q in project %q: %s", envKey, projectKey, handleLdapiErr(err).Error()), "")
				return diags, staleEnvKeys
			}
			freshlyPosted = true
			if inPriorState {
				diags.AddWarning(
					fmt.Sprintf("Environment %q of project %q was re-created with new SDK keys", envKey, projectKey),
					"The environment is in this project's prior state but LaunchDarkly no longer returned it, so it was deleted outside this resource after the plan was made. "+
						"The plan changed it, so it was created again. Its new SDK keys differ from the planned ones, so Terraform may report that the provider produced an "+
						"inconsistent result for this environment. The new keys are saved to state and the next plan has no changes for it.",
				)
			}
		}
		oldEnv, hadOld := stateEnvs[envKey]
		envPatch, d := environmentPatchFromModels(ctx, oldEnv, hadOld, env, freshlyPosted)
		diags.Append(d...)
		if diags.HasError() {
			return diags, staleEnvKeys
		}
		if len(envPatch) == 0 {
			continue
		}
		err := r.client.withConcurrency(r.client.ctx, func() error {
			_, _, e := r.client.ld.EnvironmentsApi.PatchEnvironment(r.client.ctx, projectKey, envKey).PatchOperation(envPatch).Execute()
			return e
		})
		if err != nil {
			diags.AddError(fmt.Sprintf("failed to update environment %q in project %q: %s", envKey, projectKey, handleLdapiErr(err).Error()), "")
			return diags, staleEnvKeys
		}
	}
	// Delete environments removed from config
	for envKey := range stateEnvs {
		// Already gone (deleted outside this resource): deleting it would 404.
		if desired[envKey] || !environmentExistsInProject(*project, envKey) {
			continue
		}
		err := r.client.withConcurrency(r.client.ctx, func() error {
			_, e := r.client.ld.EnvironmentsApi.DeleteEnvironment(r.client.ctx, projectKey, envKey).Execute()
			return e
		})
		if err != nil {
			diags.AddError(fmt.Sprintf("failed to delete environment %q in project %q: %s", envKey, projectKey, handleLdapiErr(err).Error()), "")
			return diags, staleEnvKeys
		}
	}
	return diags, staleEnvKeys
}

// isProjectEnvironmentDeletedOutsideResource reports whether a planned environment must be skipped rather than created.
//
// An environment that is not live is created unless its planned element is unchanged from its prior state element
// (see environmentUnchangedFromPriorState). Unchanged means it was deleted outside this resource after refresh,
// typically by destroying a separate launchdarkly_environment in the same apply while the project uses
// ignore_changes = [environments] (which makes the planned map equal prior state), or by applying with
// -refresh=false. The plan showed no write for it, so POSTing it would silently mint new SDK keys and then fail the
// apply with "inconsistent result after apply".
//
// When the plan changed the element, for example a config change that moved another environment's settings onto
// this key, the plan does show it being written, so it is created. A key new to this resource is always created.
func isProjectEnvironmentDeletedOutsideResource(existsLive, unchangedFromPriorState bool) bool {
	return !existsLive && unchangedFromPriorState
}

// environmentUnchangedFromPriorState reports whether a planned nested environment has the same user-configurable
// values as its prior state element. The computed SDK keys (api_key, mobile_key, client_side_id) are left out: the
// plan copies them from state, so they say nothing about whether the plan changed the environment.
// exclude_keys_from_state is left out too: it is never sent to LaunchDarkly, so toggling it does not ask for the
// environment to be written.
//
// A planned value that is unknown counts as unchanged (see plannedValueUnchanged).
func environmentUnchangedFromPriorState(prior, planned environmentModel) bool {
	return plannedValueUnchanged(prior.Name, planned.Name) &&
		plannedValueUnchanged(prior.Color, planned.Color) &&
		plannedValueUnchanged(prior.DefaultTTL, planned.DefaultTTL) &&
		plannedValueUnchanged(prior.SecureMode, planned.SecureMode) &&
		plannedValueUnchanged(prior.DefaultTrackEvents, planned.DefaultTrackEvents) &&
		plannedValueUnchanged(prior.RequireComments, planned.RequireComments) &&
		plannedValueUnchanged(prior.ConfirmChanges, planned.ConfirmChanges) &&
		plannedValueUnchanged(prior.Critical, planned.Critical) &&
		plannedValueUnchanged(prior.Tags, planned.Tags) &&
		plannedValueUnchanged(prior.ApprovalSettings, planned.ApprovalSettings)
}

// plannedValueUnchanged reports whether a planned value asks for the same thing as its prior state value.
//
// An unknown planned value counts as unchanged. When environments is planned from config (no ignore_changes) and
// the resource has any other change, the framework marks every Optional+Computed attribute the config omits as
// unknown, for example approval_settings.service_kind, service_config and required_approval_tags. Those unknowns
// mean "whatever the API returns", not a change the user asked for; treating them as a change would re-create an
// environment that was deleted outside this resource. Objects are compared attribute by attribute so one unknown
// attribute does not make the whole object differ.
func plannedValueUnchanged(prior, planned attr.Value) bool {
	if planned == nil || planned.IsUnknown() {
		return true
	}
	plannedObj, ok := planned.(basetypes.ObjectValue)
	if !ok || plannedObj.IsNull() {
		return planned.Equal(prior)
	}
	priorObj, ok := prior.(basetypes.ObjectValue)
	if !ok || priorObj.IsNull() || priorObj.IsUnknown() {
		return false
	}
	priorAttrs := priorObj.Attributes()
	for name, plannedAttr := range plannedObj.Attributes() {
		if !plannedValueUnchanged(priorAttrs[name], plannedAttr) {
			return false
		}
	}
	return true
}

// keepPlannedEnvironments adds the planned element of each key in keys to the read-back environments map when the
// read did not return it. Update uses it for environments it skipped as deleted outside the resource: without the
// planned element the new state would drop a key the plan holds, which Terraform rejects as an inconsistent result.
// The next refresh, which builds the map from the API only, removes them.
//
// State must not hold unknown values, and a planned element can have some: api_key and mobile_key after
// exclude_keys_from_state is turned off, or Optional+Computed attributes the config omits. Each unknown is replaced
// by the prior state value when that is known, and by null otherwise (see knownValueForState). Either satisfies the
// plan, because an unknown planned value accepts any result.
func keepPlannedEnvironments(ctx context.Context, read, planned, prior types.Map, keys []string) (types.Map, diag.Diagnostics) {
	var diags diag.Diagnostics
	if len(keys) == 0 || planned.IsNull() || planned.IsUnknown() {
		return read, diags
	}
	elements := make(map[string]attr.Value, len(read.Elements())+len(keys))
	for k, v := range read.Elements() {
		elements[k] = v
	}
	plannedElements := planned.Elements()
	var priorElements map[string]attr.Value
	if !prior.IsNull() && !prior.IsUnknown() {
		priorElements = prior.Elements()
	}
	for _, k := range keys {
		if _, ok := elements[k]; ok {
			continue
		}
		if v, ok := plannedElements[k]; ok {
			known, d := knownValueForState(ctx, v, priorElements[k])
			diags.Append(d...)
			if d.HasError() {
				return read, diags
			}
			elements[k] = known
		}
	}
	out, d := types.MapValue(environmentObjectType, elements)
	diags.Append(d...)
	return out, diags
}

// knownValueForState returns planned with every unknown value replaced by a known one, so it can be written to
// state. An unknown is replaced by the prior state value at the same position when that value is known and has the
// same type, and by null otherwise. Objects are resolved attribute by attribute; any other value that is not fully
// known is replaced as a whole.
func knownValueForState(ctx context.Context, planned, prior attr.Value) (attr.Value, diag.Diagnostics) {
	var diags diag.Diagnostics
	if plannedObj, ok := planned.(basetypes.ObjectValue); ok && !plannedObj.IsNull() && !plannedObj.IsUnknown() {
		var priorAttrs map[string]attr.Value
		if priorObj, ok := prior.(basetypes.ObjectValue); ok && !priorObj.IsNull() && !priorObj.IsUnknown() {
			priorAttrs = priorObj.Attributes()
		}
		attrs := make(map[string]attr.Value, len(plannedObj.Attributes()))
		for name, plannedAttr := range plannedObj.Attributes() {
			known, d := knownValueForState(ctx, plannedAttr, priorAttrs[name])
			diags.Append(d...)
			attrs[name] = known
		}
		if diags.HasError() {
			return planned, diags
		}
		out, d := types.ObjectValue(plannedObj.AttributeTypes(ctx), attrs)
		diags.Append(d...)
		return out, diags
	}

	tfValue, err := planned.ToTerraformValue(ctx)
	if err != nil {
		diags.AddError("failed to read a planned environment value", err.Error())
		return planned, diags
	}
	if tfValue.IsFullyKnown() {
		return planned, diags
	}
	plannedType := planned.Type(ctx)
	if prior != nil && plannedType.Equal(prior.Type(ctx)) {
		if priorTF, err := prior.ToTerraformValue(ctx); err == nil && priorTF.IsFullyKnown() {
			return prior, diags
		}
	}
	null, err := plannedType.ValueFromTerraform(ctx, tftypes.NewValue(plannedType.TerraformType(ctx), nil))
	if err != nil {
		diags.AddError("failed to build a null environment value", err.Error())
		return planned, diags
	}
	return null, diags
}

func (r *ProjectResource) readIntoModel(ctx context.Context, projectKey string, data *ProjectResourceModel, diags *diag.Diagnostics) {
	project, res, err := getFullProject(r.client, projectKey)
	if isStatusNotFound(res) {
		data.ID = types.StringNull()
		return
	}
	if err != nil {
		diags.AddError(fmt.Sprintf("failed to get project with key %q: %s", projectKey, err.Error()), "")
		return
	}

	data.ID = types.StringValue(projectKey)
	data.Key = types.StringValue(project.Key)
	data.Name = types.StringValue(project.Name)

	tagsSet, d := setFromStringSlicePreservingPlan(ctx, project.Tags, data.Tags)
	diags.Append(d...)
	data.Tags = tagsSet

	csaObj, d := projectCSAValueFromAPI(ctx, project.DefaultClientSideAvailability, data.DefaultClientSideAvailability)
	diags.Append(d...)
	data.DefaultClientSideAvailability = csaObj

	// Environments — refresh the managed keys; on import/first read
	// (null prior) surface all environments so import captures the project.
	envItems := []ldapi.Environment{}
	if project.Environments != nil {
		envItems = project.Environments.Items
	}
	envMap, d := environmentsMapFromAPI(ctx, envItems, data.Environments)
	diags.Append(d...)
	data.Environments = envMap

	// View association settings
	settings, err := getProjectViewSettings(ctx, r.client, projectKey)
	if err != nil {
		log.Printf("[WARN] failed to get view association settings for project %q: %v", projectKey, err)
		// Keep prior state for these fields; nothing to set if unknown.
		if data.RequireViewAssociationForNewFlags.IsNull() || data.RequireViewAssociationForNewFlags.IsUnknown() {
			data.RequireViewAssociationForNewFlags = types.BoolValue(false)
		}
		if data.RequireViewAssociationForNewSegments.IsNull() || data.RequireViewAssociationForNewSegments.IsUnknown() {
			data.RequireViewAssociationForNewSegments = types.BoolValue(false)
		}
		return
	}
	data.RequireViewAssociationForNewFlags = types.BoolValue(settings.RequireViewAssociationForNewFlags)
	data.RequireViewAssociationForNewSegments = types.BoolValue(settings.RequireViewAssociationForNewSegments)
}

// patchProjectAttributes issues the PATCH /projects/{key} carrying the
// project-level attributes that change in place on Update: name, tags and,
// when configured and changed, default_client_side_availability.
func (r *ProjectResource) patchProjectAttributes(ctx context.Context, projectKey string, plan, state ProjectResourceModel) diag.Diagnostics {
	var diags diag.Diagnostics

	tags, d := stringSliceFromSet(ctx, plan.Tags)
	diags.Append(d...)
	if diags.HasError() {
		return diags
	}

	patches := []ldapi.PatchOperation{
		patchReplace("/name", plan.Name.ValueString()),
		patchReplace("/tags", &tags),
	}

	csaPlanned := !plan.DefaultClientSideAvailability.IsNull() && !plan.DefaultClientSideAvailability.IsUnknown()
	csaChanged := !plan.DefaultClientSideAvailability.Equal(state.DefaultClientSideAvailability)
	if csaPlanned && csaChanged {
		csa, d := csaPostFromObject(ctx, plan.DefaultClientSideAvailability)
		diags.Append(d...)
		if diags.HasError() {
			return diags
		}
		patches = append(patches, patchReplace("/defaultClientSideAvailability", csa))
	}

	err := r.client.withConcurrency(r.client.ctx, func() error {
		_, _, e := r.client.ld.ProjectsApi.PatchProject(r.client.ctx, projectKey).PatchOperation(patches).Execute()
		return e
	})
	if err != nil {
		diags.AddError(fmt.Sprintf("failed to update project with key %q: %s", projectKey, handleLdapiErr(err).Error()), "")
	}
	return diags
}

// projectPostFromPlan builds the POST /projects body from the plan. Every
// attribute the API accepts at create time rides on the POST: name, key,
// tags, default_client_side_availability and the nested environments.
//
// This matters for authorization, not just for saving a round-trip.
// LaunchDarkly evaluates POST /projects against the key and tags in the
// request body, and custom-role policies routinely scope project access by
// tag (e.g. `proj/team-*;team-tag`). A POST that omits the tags is checked
// against an untagged project and denied, and a follow-up PATCH /tags is
// checked against the project's current (still empty) tags and denied too,
// so a tag-scoped role could never create a project through Terraform.
func projectPostFromPlan(ctx context.Context, plan ProjectResourceModel) (ldapi.ProjectPost, diag.Diagnostics) {
	var diags diag.Diagnostics
	post := ldapi.ProjectPost{
		Name: plan.Name.ValueString(),
		Key:  plan.Key.ValueString(),
	}

	tags, d := stringSliceFromSet(ctx, plan.Tags)
	diags.Append(d...)
	if diags.HasError() {
		return post, diags
	}
	if len(tags) > 0 {
		post.Tags = tags
	}

	csa, d := csaPostFromObject(ctx, plan.DefaultClientSideAvailability)
	diags.Append(d...)
	if diags.HasError() {
		return post, diags
	}
	if csa != nil {
		post.DefaultClientSideAvailability = &ldapi.DefaultClientSideAvailabilityPost{
			UsingEnvironmentId: csa.UsingEnvironmentId,
			UsingMobileKey:     csa.UsingMobileKey,
		}
	}

	envPosts, d := environmentPostsFromPlan(ctx, plan.Environments)
	diags.Append(d...)
	if diags.HasError() {
		return post, diags
	}
	if len(envPosts) > 0 {
		post.Environments = envPosts
	}
	return post, diags
}

// csaPostFromObject extracts UsingEnvironmentId / UsingMobileKey from a
// framework client-side-availability object (shared by feature_flag's
// client_side_availability and project's default_client_side_availability).
func csaPostFromObject(ctx context.Context, o types.Object) (*ldapi.ClientSideAvailabilityPost, diag.Diagnostics) {
	if o.IsNull() || o.IsUnknown() {
		return nil, nil
	}
	type csaModel struct {
		UsingEnvironmentId types.Bool `tfsdk:"using_environment_id"`
		UsingMobileKey     types.Bool `tfsdk:"using_mobile_key"`
	}
	var m csaModel
	diags := o.As(ctx, &m, basetypes.ObjectAsOptions{})
	if diags.HasError() {
		return nil, diags
	}
	return &ldapi.ClientSideAvailabilityPost{
		UsingEnvironmentId: m.UsingEnvironmentId.ValueBool(),
		UsingMobileKey:     m.UsingMobileKey.ValueBool(),
	}, diags
}
