package launchdarkly

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"reflect"

	"github.com/hashicorp/terraform-plugin-sdk/v2/diag"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	ldapi "github.com/launchdarkly/api-client-go/v22"
)

// We assign a custom diff in cases where the customer has not assigned a default for CSA or IIS in config
// in order to respect the LD backend defaults and reflect that in our plans
func customizeProjectDiff(ctx context.Context, diff *schema.ResourceDiff, v interface{}) error {
	projectKey, _ := diff.Get(KEY).(string)
	if envKey, dup := duplicateEnvironmentKey(interfaceSliceFromAny(diff.Get(ENVIRONMENTS))); dup {
		return duplicateEnvironmentKeyError(projectKey, envKey)
	}

	config := diff.GetRawConfig()

	// Upjet may omit both deprecated IIS/CSA attributes from the embedded schema entirely; skip this
	// CustomizeDiff workaround when neither appears on the raw config object type (avoids SetNew noise).
	if ty := config.Type(); ty.IsObjectType() {
		if !ty.HasAttribute(INCLUDE_IN_SNIPPET) && !ty.HasAttribute(DEFAULT_CLIENT_SIDE_AVAILABILITY) {
			return nil
		}
	}

	// Below values will exist due to the schema, we need to check if they are all null.
	// Use safe cty access for embedded providers (Upjet) where raw config may omit attributes.
	snippetInConfig := ctyObjectGetAttr(config, INCLUDE_IN_SNIPPET)
	csaInConfig := ctyObjectGetAttr(config, DEFAULT_CLIENT_SIDE_AVAILABILITY)

	// If we have no keys in the CSA block in the config (length is 0) we know the customer hasn't set any CSA values
	csaKeys := ctyValueListElements(csaInConfig)
	if len(csaKeys) == 0 {
		// When we have no values for either clienSideAvailability or includeInSnippet
		// Force an UPDATE call by setting a new value for INCLUDE_IN_SNIPPET in the diff according to project defaults
		if snippetInConfig.IsNull() {
			// We set our values to the LD backend defaults in order to guarantee an update call happening
			// If we don't do this, we can run into an edge case described below
			// IF previous value of INCLUDE_IN_SNIPPET was false
			// AND the project default value for INCLUDE_IN_SNIPPET is true
			// AND the customer removes the INCLUDE_IN_SNIPPET key from the config without replacing with defaultCSA
			// The read would assume no changes are needed, HOWEVER we need to jump back to LD set defaults
			// Hence the setting below
			err := resourceDiffSetNewSkipMissingKey(diff, INCLUDE_IN_SNIPPET, false)
			if err != nil {
				return err
			}
			err = resourceDiffSetNewSkipMissingKey(diff, DEFAULT_CLIENT_SIDE_AVAILABILITY, []map[string]interface{}{{
				USING_ENVIRONMENT_ID: false,
				USING_MOBILE_KEY:     true,
			}})
			if err != nil {
				return err
			}

		}

	}

	return nil
}
func resourceProject() *schema.Resource {
	return &schema.Resource{
		CreateContext: resourceProjectCreate,
		ReadContext:   resourceProjectRead,
		UpdateContext: resourceProjectUpdate,
		DeleteContext: resourceProjectDelete,
		Exists:        resourceProjectExists,

		CustomizeDiff: customizeProjectDiff,

		Importer: &schema.ResourceImporter{
			StateContext: resourceProjectImport,
		},

		Description: `Provides a LaunchDarkly project resource.

This resource allows you to create and manage projects within your LaunchDarkly organization.`,

		Schema: map[string]*schema.Schema{
			KEY: {
				Type:             schema.TypeString,
				Required:         true,
				Description:      addForceNewDescription("The project's unique key.", true),
				ForceNew:         true,
				ValidateDiagFunc: validateKeyAndLength(1, 100),
			},
			NAME: {
				Type:        schema.TypeString,
				Required:    true,
				Description: "The project's name.",
			},
			INCLUDE_IN_SNIPPET: {
				Type:          schema.TypeBool,
				Optional:      true,
				Description:   "Whether feature flags created under the project should be available to client-side SDKs by default. Please migrate to `default_client_side_availability` to maintain future compatibility.",
				Computed:      true,
				Deprecated:    "'include_in_snippet' is now deprecated. Please migrate to 'default_client_side_availability' to maintain future compatibility.",
				ConflictsWith: []string{DEFAULT_CLIENT_SIDE_AVAILABILITY},
			},
			DEFAULT_CLIENT_SIDE_AVAILABILITY: {
				Type:     schema.TypeList,
				Optional: true,
				// Can't set defaults for lists/sets :( https://github.com/hashicorp/terraform-plugin-sdk/issues/142
				// Since we can't set defaults, we run into misleading plans when users remove this attribute from their config
				// As the plan output suggests the values will be changed to -> null, when we actually have LD set defaults of false and true respectively
				// Sorting that by using Computed for now
				Computed:      true,
				Description:   "A block describing which client-side SDKs can use new flags by default.",
				ConflictsWith: []string{INCLUDE_IN_SNIPPET},
				Elem: &schema.Resource{
					Schema: map[string]*schema.Schema{
						USING_ENVIRONMENT_ID: {
							Type:     schema.TypeBool,
							Required: true,
						},
						USING_MOBILE_KEY: {
							Type:     schema.TypeBool,
							Required: true,
						},
					},
				},
			},
			TAGS: tagsSchema(tagsSchemaOptions{isDataSource: false}),
			ENVIRONMENTS: {
				Type:        schema.TypeList,
				Required:    true,
				Description: "List of nested `environments` blocks describing LaunchDarkly environments that belong to the project. When managing LaunchDarkly projects in Terraform, you should always manage your environments as nested project resources.\n\n-> **Note:** Mixing the use of nested `environments` blocks and [`launchdarkly_environment`](/docs/providers/launchdarkly/r/environment.html) resources is not recommended. `launchdarkly_environment` resources should only be used when the encapsulating project is not managed in Terraform.",
				Computed:    false,
				Elem: &schema.Resource{
					Schema: environmentSchema(environmentSchemaOptions{forProject: true, isDataSource: false}),
				},
			},
			REQUIRE_VIEW_ASSOCIATION_FOR_NEW_FLAGS: {
				Type:        schema.TypeBool,
				Optional:    true,
				Default:     false,
				Description: "Whether new flags created in this project must be associated with at least one view.",
			},
			REQUIRE_VIEW_ASSOCIATION_FOR_NEW_SEGMENTS: {
				Type:        schema.TypeBool,
				Optional:    true,
				Default:     false,
				Description: "Whether new segments created in this project must be associated with at least one view.",
			},
		},
	}
}

func resourceProjectCreate(ctx context.Context, d *schema.ResourceData, metaRaw interface{}) diag.Diagnostics {
	var diags diag.Diagnostics
	client := metaRaw.(*Client)
	projectKey := d.Get(KEY).(string)
	name := d.Get(NAME).(string)
	envs := environmentPostsFromResourceData(d)

	d.SetId(projectKey)
	projectBody := ldapi.ProjectPost{
		Name: name,
		Key:  projectKey,
	}

	if len(envs) > 0 {
		projectBody.Environments = envs
	}

	var err error
	err = client.withConcurrency(client.ctx, func() error {
		_, _, err = client.ld.ProjectsApi.PostProject(client.ctx).ProjectPost(projectBody).Execute()
		return err
	})
	if err != nil {
		if !isTimeoutError(err) {
			return diag.Errorf("failed to create project with name %s and projectKey %s: %v", name, projectKey, handleLdapiErr(err))
		}
		fmt.Printf("[DEBUG] Network timeout when making the API call to create project %q. This can happen when there are 20+ environments. In most cases the Terraform apply will still succeed.\n", projectKey)
	}

	// ld's api does not allow tags to be passed in during project creation so we do an update
	updateDiags := resourceProjectUpdate(ctx, d, metaRaw)
	if updateDiags.HasError() {
		updateDiags = append(updateDiags, diag.Diagnostic{
			Severity: diag.Error,
			Summary:  fmt.Sprintf("failed to update project with name %s and projectKey %s: %v", name, projectKey, err),
		})
		return updateDiags
	}
	return diags
}

func resourceProjectRead(ctx context.Context, d *schema.ResourceData, metaRaw interface{}) diag.Diagnostics {
	return projectRead(ctx, d, metaRaw, false)
}

// buildProjectUpdatePatches assembles the JSON Patch document for resourceProjectUpdate.
// Extracted so the CSA/IIS fallback decision can be unit-tested without a live LD client.
func buildProjectUpdatePatches(d *schema.ResourceData) []ldapi.PatchOperation {
	projName := d.Get(NAME)
	projTags := stringsFromResourceData(d, TAGS)
	includeInSnippet := optionalBoolFromResourceData(d, INCLUDE_IN_SNIPPET, false)

	snippetHasChange := d.HasChange(INCLUDE_IN_SNIPPET)
	clientSideHasChange := d.HasChange(DEFAULT_CLIENT_SIDE_AVAILABILITY)
	// GetOkExists is 'deprecated', but needed as optional booleans set to false return a 'false' ok value from GetOk
	// Also not really deprecated as they are keeping it around pending a replacement https://github.com/hashicorp/terraform-plugin-sdk/pull/350#issuecomment-597888969
	//nolint:staticcheck // SA1019
	_, includeInSnippetOk := d.GetOkExists(INCLUDE_IN_SNIPPET)
	_, clientSideAvailabilityOk := d.GetOk(DEFAULT_CLIENT_SIDE_AVAILABILITY)
	defaultClientSideAvailability := &ldapi.ClientSideAvailabilityPost{
		UsingEnvironmentId: optionalBoolFromResourceData(d, fmt.Sprintf("%s.0.using_environment_id", DEFAULT_CLIENT_SIDE_AVAILABILITY), false),
		UsingMobileKey:     optionalBoolFromResourceData(d, fmt.Sprintf("%s.0.using_mobile_key", DEFAULT_CLIENT_SIDE_AVAILABILITY), false),
	}

	patch := []ldapi.PatchOperation{
		patchReplace("/name", &projName),
		patchReplace("/tags", &projTags),
	}

	// Upjet/embedded schemas may strip the deprecated INCLUDE_IN_SNIPPET and the
	// DEFAULT_CLIENT_SIDE_AVAILABILITY block. In that case neither attribute is in the user's
	// config and we must not append a fallback /defaultClientSideAvailability patch — doing so
	// would overwrite server-side defaults on every "tags only" update.
	schemaExposesCSAOrIIS := rawConfigHasAnyAttr(d.GetRawConfig(), INCLUDE_IN_SNIPPET, DEFAULT_CLIENT_SIDE_AVAILABILITY)

	switch {
	case clientSideAvailabilityOk && clientSideHasChange:
		patch = append(patch, patchReplace("/defaultClientSideAvailability", defaultClientSideAvailability))
	case includeInSnippetOk && snippetHasChange:
		// If includeInSnippet is set, still use clientSideAvailability behind the scenes in order to switch UsingMobileKey to false if needed
		patch = append(patch, patchReplace("/defaultClientSideAvailability", &ldapi.ClientSideAvailabilityPost{
			UsingEnvironmentId: includeInSnippet,
			UsingMobileKey:     true,
		}))
	case schemaExposesCSAOrIIS:
		// If the user doesn't set either CSA or IIS in config, we set defaults to match API behaviour.
		// Only do this when the schema actually exposes those attributes; otherwise we'd overwrite
		// server-side state that the user never opted into managing via Terraform.
		patch = append(patch, patchReplace("/defaultClientSideAvailability", &ldapi.ClientSideAvailabilityPost{
			UsingEnvironmentId: false,
			UsingMobileKey:     true,
		}))
	}

	return patch
}

// duplicateEnvironmentKey returns the first environment key that appears more than once in envs. Empty keys are
// ignored: at plan time they stand for keys that are not known yet.
func duplicateEnvironmentKey(envs []interface{}) (string, bool) {
	seen := make(map[string]bool, len(envs))
	for _, envKey := range rawEnvironmentConfigsToKeyList(envs) {
		if envKey == "" {
			continue
		}
		if seen[envKey] {
			return envKey, true
		}
		seen[envKey] = true
	}
	return "", false
}

// duplicateEnvironmentKeyError rejects a plan whose environments list holds the same key twice. Besides a config
// typo, this happens when ignore_changes targets an environments index (for example environments[1]) and an
// environment before that index was deleted outside Terraform: refresh removes it from state, the list compacts, and
// Terraform copies a different environment into the ignored position. Applying such a plan would delete the live
// environment that was pushed out of the list, so it is refused before anything is sent to LaunchDarkly.
func duplicateEnvironmentKeyError(projectKey, envKey string) error {
	return fmt.Errorf("environment %q appears more than once in the planned environments of project %q. "+
		"If the configuration lists it once, this comes from an index-based ignore_changes rule such as "+
		"ignore_changes = [environments[1]] after an environment before that index was deleted outside Terraform, "+
		"which moves a different environment into the ignored position. Nothing was changed, to avoid deleting the "+
		"wrong environment. Use ignore_changes = [environments], or update the environments in the configuration to "+
		"match LaunchDarkly", envKey, projectKey)
}

// projectEnvironmentAction is what resourceProjectUpdate does with one environment from the planned list.
type projectEnvironmentAction int

const (
	projectEnvironmentPatch projectEnvironmentAction = iota
	projectEnvironmentCreate
	projectEnvironmentSkip
)

// planProjectEnvironmentAction decides how resourceProjectUpdate handles one environment from the planned list.
//
// An environment that is not live is created unless the planned element for its key is unchanged from the prior
// state element for that key. Unchanged means the environment was deleted outside this resource after refresh,
// typically by destroying a separate launchdarkly_environment resource in the same apply while the project uses
// ignore_changes = [environments] (or by applying with -refresh=false). The plan showed no create for it, so
// re-creating it would silently mint new SDK keys; it is skipped instead and drops out of state on the read that
// follows. A later plan adds it back if the config still declares it and environments are not ignored.
//
// When the planned element differs from the prior one (for example a config change moved another environment onto
// a key whose environment was deleted outside Terraform), the plan does show that key being written, so it is
// created. A key new to this resource is always created.
//
// An empty key comes only from a broken element that older provider versions left in state; it is never sent to
// the API.
func planProjectEnvironmentAction(envKey string, existsLive, unchangedFromPriorState bool) projectEnvironmentAction {
	switch {
	case envKey == "":
		return projectEnvironmentSkip
	case existsLive:
		return projectEnvironmentPatch
	case unchangedFromPriorState:
		return projectEnvironmentSkip
	default:
		return projectEnvironmentCreate
	}
}

// projectEnvironmentConfigurableKeys are the nested environment attributes a user sets. The computed SDK keys
// (api_key, mobile_key, client_side_id) are left out: they say nothing about whether the plan changed the
// environment.
var projectEnvironmentConfigurableKeys = []string{
	NAME,
	COLOR,
	DEFAULT_TTL,
	SECURE_MODE,
	DEFAULT_TRACK_EVENTS,
	REQUIRE_COMMENTS,
	CONFIRM_CHANGES,
	CRITICAL,
	TAGS,
	APPROVAL_SETTINGS,
}

// projectEnvironmentUnchanged reports whether a planned nested environment has the same user-configurable values as
// its prior state element. getEnvironmentUpdatePatches cannot answer this: it emits replace patches for every
// attribute whether or not it changed.
func projectEnvironmentUnchanged(prior, planned map[string]interface{}) bool {
	for _, k := range projectEnvironmentConfigurableKeys {
		if !schemaValuesEqual(prior[k], planned[k]) {
			return false
		}
	}
	return true
}

// schemaValuesEqual compares two values read from SDKv2 ResourceData. *schema.Set values are compared by element
// hash (reflect.DeepEqual cannot compare them because they hold a hash func), and a nil value equals an empty list,
// set or map, since an unset nested block can be read back as either.
func schemaValuesEqual(a, b interface{}) bool {
	if isEmptySchemaValue(a) && isEmptySchemaValue(b) {
		return true
	}
	switch av := a.(type) {
	case *schema.Set:
		bv, ok := b.(*schema.Set)
		return ok && av.Equal(bv)
	case []interface{}:
		bv, ok := b.([]interface{})
		if !ok || len(av) != len(bv) {
			return false
		}
		for i := range av {
			if !schemaValuesEqual(av[i], bv[i]) {
				return false
			}
		}
		return true
	case map[string]interface{}:
		bv, ok := b.(map[string]interface{})
		if !ok {
			return false
		}
		for k := range av {
			if !schemaValuesEqual(av[k], bv[k]) {
				return false
			}
		}
		for k := range bv {
			if _, seen := av[k]; !seen && !schemaValuesEqual(nil, bv[k]) {
				return false
			}
		}
		return true
	default:
		return reflect.DeepEqual(a, b)
	}
}

func isEmptySchemaValue(v interface{}) bool {
	switch tv := v.(type) {
	case nil:
		return true
	case *schema.Set:
		return tv == nil || tv.Len() == 0
	case []interface{}:
		return len(tv) == 0
	case map[string]interface{}:
		return len(tv) == 0
	default:
		return false
	}
}

func skippedProjectEnvironmentWarning(projectKey, envKey string) diag.Diagnostic {
	log.Printf("[WARN] project %q: not creating or updating environment %q, which is in prior state but not in LaunchDarkly", projectKey, envKey)
	if envKey == "" {
		return diag.Diagnostic{
			Severity: diag.Warning,
			Summary:  fmt.Sprintf("Removed an environment with an empty key from the state of project %q", projectKey),
			Detail:   "Older provider versions could leave an empty element in a project's environments after an environment was deleted outside the project resource. It was not sent to LaunchDarkly and has been removed from state.",
		}
	}
	return diag.Diagnostic{
		Severity: diag.Warning,
		Summary:  fmt.Sprintf("Environment %q of project %q no longer exists and was not re-created", envKey, projectKey),
		Detail:   "The environment is in this project's prior state but LaunchDarkly no longer returns it, so it was deleted outside this resource (for example by destroying a launchdarkly_environment resource). It has been removed from the project's state. If the configuration still declares it in environments and environments are not in ignore_changes, the next plan will show it being created.",
	}
}

func resourceProjectUpdate(ctx context.Context, d *schema.ResourceData, metaRaw interface{}) diag.Diagnostics {
	var diags diag.Diagnostics
	client := metaRaw.(*Client)
	projectKey := d.Get(KEY).(string)

	// customizeProjectDiff already rejects this at plan time; check again before the first write.
	if envKey, dup := duplicateEnvironmentKey(getOptionalInterfaceSlice(d, ENVIRONMENTS)); dup {
		return diag.FromErr(duplicateEnvironmentKeyError(projectKey, envKey))
	}

	patch := buildProjectUpdatePatches(d)

	var err error
	err = client.withConcurrency(client.ctx, func() error {
		_, _, err = client.ld.ProjectsApi.PatchProject(client.ctx, projectKey).PatchOperation(patch).Execute()
		return err
	})
	if err != nil {
		return diag.Errorf("failed to update project with key %q: %s", projectKey, handleLdapiErr(err))
	}

	// Update view association requirement settings if changed
	// These are handled separately via raw HTTP since they're not in the official API client
	flagsRequiredChanged := d.HasChange(REQUIRE_VIEW_ASSOCIATION_FOR_NEW_FLAGS)
	segmentsRequiredChanged := d.HasChange(REQUIRE_VIEW_ASSOCIATION_FOR_NEW_SEGMENTS)
	if flagsRequiredChanged || segmentsRequiredChanged {
		flagsRequired := optionalBoolFromResourceData(d, REQUIRE_VIEW_ASSOCIATION_FOR_NEW_FLAGS, false)
		segmentsRequired := optionalBoolFromResourceData(d, REQUIRE_VIEW_ASSOCIATION_FOR_NEW_SEGMENTS, false)
		err = patchProjectViewSettings(ctx, client, projectKey, flagsRequired, segmentsRequired, flagsRequiredChanged, segmentsRequiredChanged)
		if err != nil {
			return diag.Errorf("failed to update view association settings for project %q: %s", projectKey, err)
		}
	}

	// Update environments if necessary
	oldSchemaEnvList, newSchemaEnvList := d.GetChange(ENVIRONMENTS)
	// Get the project so we can see if we need to create any environments or just update existing environments
	project, _, err := getFullProject(client, projectKey)
	if err != nil {
		return diag.Errorf("failed to load project %q before updating environments: %s", projectKey, handleLdapiErr(err))
	}

	environmentConfigs := interfaceSliceFromAny(newSchemaEnvList)
	oldEnvironmentConfigs := interfaceSliceFromAny(oldSchemaEnvList)
	oldEnvConfigsForCompare := make(map[string]map[string]interface{}, len(oldEnvironmentConfigs))
	for _, env := range oldEnvironmentConfigs {
		envConfig := env.(map[string]interface{})
		envKey := envConfig[KEY].(string)
		oldEnvConfigsForCompare[envKey] = envConfig
	}

	// save envs in a key:config map so we can more easily figure out which need to be patchRemoved after
	var envConfigsForCompare = make(map[string]map[string]interface{}, len(environmentConfigs))
	for _, env := range environmentConfigs {

		envConfig := env.(map[string]interface{})
		envKey := envConfig[KEY].(string)
		envConfigsForCompare[envKey] = envConfig
		priorEnvConfig, inPriorState := oldEnvConfigsForCompare[envKey]
		unchanged := inPriorState && projectEnvironmentUnchanged(priorEnvConfig, envConfig)
		switch planProjectEnvironmentAction(envKey, environmentExistsInProject(*project, envKey), unchanged) {
		case projectEnvironmentSkip:
			diags = append(diags, skippedProjectEnvironmentWarning(projectKey, envKey))
			continue
		case projectEnvironmentCreate:
			envPost := environmentPostFromResourceData(env)
			var err error
			err = client.withConcurrency(client.ctx, func() error {
				_, _, err = client.ld.EnvironmentsApi.PostEnvironment(client.ctx, projectKey).EnvironmentPost(envPost).Execute()
				return err
			})
			if err != nil {
				return diag.Errorf("failed to create environment %q in project %q: %s", envKey, projectKey, handleLdapiErr(err))
			}
		}

		var oldEnvConfig map[string]interface{}
		if rawOldConfig, ok := oldEnvConfigsForCompare[envKey]; ok {
			oldEnvConfig = rawOldConfig
		}
		// by default patching an env that was not recently tracked in the state will import it into the tf state
		patch, err := getEnvironmentUpdatePatches(oldEnvConfig, envConfig)
		if err != nil {
			return diag.FromErr(err)
		}
		err = client.withConcurrency(client.ctx, func() error {
			_, _, err = client.ld.EnvironmentsApi.PatchEnvironment(client.ctx, projectKey, envKey).PatchOperation(patch).Execute()
			return err
		})
		if err != nil {
			return diag.Errorf("failed to update project environment with key %q for project: %q: %+v", envKey, projectKey, handleLdapiErr(err))
		}
	}
	// we also want to delete environments that were previously tracked in state and have been removed from the config
	old, _ := d.GetChange(ENVIRONMENTS)
	oldEnvs := interfaceSliceFromAny(old)
	for _, env := range oldEnvs {
		envConfig := env.(map[string]interface{})
		envKey := envConfig[KEY].(string)
		// Skip environments that are already gone (deleted outside this resource, or an empty element left in
		// state by older provider versions): deleting them would fail with a 404.
		if _, persists := envConfigsForCompare[envKey]; !persists && environmentExistsInProject(*project, envKey) {
			err = client.withConcurrency(client.ctx, func() error {
				_, err = client.ld.EnvironmentsApi.DeleteEnvironment(client.ctx, projectKey, envKey).Execute()
				return err
			})
			if err != nil {
				return diag.Errorf("failed to delete environment %q in project %q: %s", envKey, projectKey, handleLdapiErr(err))
			}
		}
	}

	return append(diags, resourceProjectRead(ctx, d, metaRaw)...)
}

func resourceProjectDelete(ctx context.Context, d *schema.ResourceData, metaRaw interface{}) diag.Diagnostics {
	var diags diag.Diagnostics

	client := metaRaw.(*Client)
	projectKey := d.Get(KEY).(string)

	var err error
	err = client.withConcurrency(client.ctx, func() error {
		_, err = client.ld.ProjectsApi.DeleteProject(client.ctx, projectKey).Execute()
		return err
	})
	if err != nil {
		if !isTimeoutError(err) {
			return diag.Errorf("failed to delete project with key %q: %s", projectKey, handleLdapiErr(err))
		}
		fmt.Printf("[DEBUG] Got a network timeout error when deleting project %q. This can happen when the project has 20+ environments.\n", projectKey)
	}

	return diags
}

func resourceProjectExists(d *schema.ResourceData, metaRaw interface{}) (bool, error) {
	return projectExists(d.Get(KEY).(string), metaRaw.(*Client))
}

func projectExists(projectKey string, client *Client) (bool, error) {
	var res *http.Response
	var err error
	err = client.withConcurrency(client.ctx, func() error {
		_, res, err = client.ld.ProjectsApi.GetProject(client.ctx, projectKey).Execute()
		return err
	})
	if isStatusNotFound(res) {
		log.Println("got 404 when getting project. returning false.")
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("failed to get project with key %q: %v", projectKey, handleLdapiErr(err))
	}

	return true, nil
}

func resourceProjectImport(ctx context.Context, d *schema.ResourceData, meta interface{}) ([]*schema.ResourceData, error) {
	_ = d.Set(KEY, d.Id())

	return []*schema.ResourceData{d}, nil
}
