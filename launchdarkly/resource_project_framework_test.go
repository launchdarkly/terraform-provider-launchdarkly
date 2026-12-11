package launchdarkly

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	ldapi "github.com/launchdarkly/api-client-go/v25"
	"github.com/stretchr/testify/require"
)

func TestViewAssociationSettingNeedsPatch(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		plan     types.Bool
		state    types.Bool
		isCreate bool
		want     bool
	}{
		{
			name:     "create default false does not patch",
			plan:     types.BoolValue(false),
			isCreate: true,
			want:     false,
		},
		{
			name:     "create unset does not patch",
			plan:     types.BoolNull(),
			isCreate: true,
			want:     false,
		},
		{
			name:     "create true patches",
			plan:     types.BoolValue(true),
			isCreate: true,
			want:     true,
		},
		{
			name:  "update unchanged false does not patch",
			plan:  types.BoolValue(false),
			state: types.BoolValue(false),
			want:  false,
		},
		{
			name:  "update unchanged true does not patch",
			plan:  types.BoolValue(true),
			state: types.BoolValue(true),
			want:  false,
		},
		{
			name:  "update false to true patches",
			plan:  types.BoolValue(true),
			state: types.BoolValue(false),
			want:  true,
		},
		{
			name:  "update true to false patches",
			plan:  types.BoolValue(false),
			state: types.BoolValue(true),
			want:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tt.want, viewAssociationSettingNeedsPatch(tt.plan, tt.state, tt.isCreate))
		})
	}
}

// testEnvPlanObject builds a fully-populated nested-environment plan object
// as the framework would hand it to Create (every Optional+Computed bool
// resolved to a concrete value by its default or the config).
func testEnvPlanObject(t *testing.T, key string, tags []string, approvals types.Object) types.Object {
	t.Helper()
	tagVals := make([]attr.Value, 0, len(tags))
	for _, tag := range tags {
		tagVals = append(tagVals, types.StringValue(tag))
	}
	tagSet := types.SetNull(types.StringType)
	if len(tags) > 0 {
		tagSet = types.SetValueMust(types.StringType, tagVals)
	}
	return types.ObjectValueMust(environmentAttrTypes, map[string]attr.Value{
		KEY:                  types.StringValue(key),
		NAME:                 types.StringValue("Production"),
		COLOR:                types.StringValue("ff0000"),
		CRITICAL:             types.BoolValue(true),
		API_KEY:              types.StringUnknown(),
		MOBILE_KEY:           types.StringUnknown(),
		CLIENT_SIDE_ID:       types.StringUnknown(),
		DEFAULT_TTL:          types.Int64Value(15),
		SECURE_MODE:          types.BoolValue(true),
		DEFAULT_TRACK_EVENTS: types.BoolValue(true),
		REQUIRE_COMMENTS:     types.BoolValue(true),
		CONFIRM_CHANGES:      types.BoolValue(true),
		TAGS:                 tagSet,
		APPROVAL_SETTINGS:    approvals,
		// Config-only opt-in; left unset as in a default config.
		EXCLUDE_KEYS_FROM_STATE: types.BoolNull(),
	})
}

func testApprovalSettingsObject() types.Object {
	return types.ObjectValueMust(frameworkApprovalSettingsObjectAttrTypes, map[string]attr.Value{
		REQUIRED:                    types.BoolValue(true),
		CAN_REVIEW_OWN_REQUEST:      types.BoolValue(false),
		MIN_NUM_APPROVALS:           types.Int64Value(2),
		CAN_APPLY_DECLINED_CHANGES:  types.BoolValue(true),
		REQUIRED_APPROVAL_TAGS:      types.ListNull(types.StringType),
		SERVICE_KIND:                types.StringValue("launchdarkly"),
		SERVICE_CONFIG:              types.MapNull(types.StringType),
		AUTO_APPLY_APPROVED_CHANGES: types.BoolValue(false),
	})
}

func patchPaths(ops []ldapi.PatchOperation) []string {
	paths := make([]string, 0, len(ops))
	for _, op := range ops {
		paths = append(paths, op.Path)
	}
	return paths
}

// TestProjectPostFromPlan_CarriesCreateTimeAttributes pins the fix for
// tag-scoped project creation: tags, default_client_side_availability and
// the environments' full shape must be on the POST body, because
// LaunchDarkly authorizes POST /projects against the key and tags in the
// request and a tag-scoped role denies an untagged create.
func TestProjectPostFromPlan_CarriesCreateTimeAttributes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	plan := ProjectResourceModel{
		Key:  types.StringValue("team-a-proj"),
		Name: types.StringValue("Team A"),
		Tags: types.SetValueMust(types.StringType, []attr.Value{
			types.StringValue("FG-FeatureManagement"),
			types.StringValue("terraform"),
		}),
		DefaultClientSideAvailability: types.ObjectValueMust(projectCSAAttrTypes, map[string]attr.Value{
			USING_ENVIRONMENT_ID: types.BoolValue(true),
			USING_MOBILE_KEY:     types.BoolValue(false),
		}),
		Environments: types.MapValueMust(environmentObjectType, map[string]attr.Value{
			"production": testEnvPlanObject(t, "production", []string{"prod"}, types.ObjectNull(frameworkApprovalSettingsObjectAttrTypes)),
		}),
	}

	post, diags := projectPostFromPlan(ctx, plan)
	require.False(t, diags.HasError(), diags)

	require.Equal(t, "team-a-proj", post.Key)
	require.Equal(t, "Team A", post.Name)
	require.ElementsMatch(t, []string{"FG-FeatureManagement", "terraform"}, post.Tags)
	require.NotNil(t, post.DefaultClientSideAvailability)
	require.True(t, post.DefaultClientSideAvailability.UsingEnvironmentId)
	require.False(t, post.DefaultClientSideAvailability.UsingMobileKey)

	require.Len(t, post.Environments, 1)
	env := post.Environments[0]
	require.Equal(t, "production", env.Key)
	require.Equal(t, "Production", env.Name)
	require.Equal(t, "ff0000", env.Color)
	require.Equal(t, []string{"prod"}, env.Tags)
	require.NotNil(t, env.DefaultTtl)
	require.EqualValues(t, 15, *env.DefaultTtl)
	for name, got := range map[string]*bool{
		"secureMode":         env.SecureMode,
		"defaultTrackEvents": env.DefaultTrackEvents,
		"requireComments":    env.RequireComments,
		"confirmChanges":     env.ConfirmChanges,
		"critical":           env.Critical,
	} {
		require.NotNil(t, got, name)
		require.True(t, *got, name)
	}
}

// TestProjectPostFromPlan_OmitsUnsetOptionals: attributes the user did not
// configure stay off the POST body so the API applies its own defaults.
func TestProjectPostFromPlan_OmitsUnsetOptionals(t *testing.T) {
	t.Parallel()

	plan := ProjectResourceModel{
		Key:                           types.StringValue("bare"),
		Name:                          types.StringValue("Bare"),
		Tags:                          types.SetNull(types.StringType),
		DefaultClientSideAvailability: types.ObjectNull(projectCSAAttrTypes),
		Environments:                  types.MapNull(environmentObjectType),
	}

	post, diags := projectPostFromPlan(context.Background(), plan)
	require.False(t, diags.HasError(), diags)
	require.Nil(t, post.Tags)
	require.Nil(t, post.DefaultClientSideAvailability)
	// environments is the exception: an omitted field makes LaunchDarkly
	// create its default environments, so a null value is sent as [].
	require.NotNil(t, post.Environments)
	require.Empty(t, post.Environments)
}

// TestProjectPostFromPlan_EmptyEnvironments: both an omitted (null) and an
// empty environments map serialise as an explicit "environments":[] so the
// project is created with no environments rather than LaunchDarkly's
// defaults. The API client drops the field only for a nil slice.
func TestProjectPostFromPlan_EmptyEnvironments(t *testing.T) {
	t.Parallel()

	for name, envs := range map[string]types.Map{
		"null":  types.MapNull(environmentObjectType),
		"empty": types.MapValueMust(environmentObjectType, map[string]attr.Value{}),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			plan := ProjectResourceModel{
				Key:                           types.StringValue("bare"),
				Name:                          types.StringValue("Bare"),
				Tags:                          types.SetNull(types.StringType),
				DefaultClientSideAvailability: types.ObjectNull(projectCSAAttrTypes),
				Environments:                  envs,
			}
			post, diags := projectPostFromPlan(context.Background(), plan)
			require.False(t, diags.HasError(), diags)
			body, err := json.Marshal(post)
			require.NoError(t, err)
			require.Contains(t, string(body), `"environments":[]`)
		})
	}
}

func TestRemovedEnvKeys(t *testing.T) {
	t.Parallel()

	envMap := func(keys ...string) types.Map {
		els := map[string]attr.Value{}
		for _, k := range keys {
			els[k] = testEnvPlanObject(t, k, nil, types.ObjectNull(frameworkApprovalSettingsObjectAttrTypes))
		}
		return types.MapValueMust(environmentObjectType, els)
	}

	tests := []struct {
		name        string
		plan, state types.Map
		want        []string
	}{
		{"null plan deletes nothing", types.MapNull(environmentObjectType), envMap("prod", "test"), nil},
		{"unknown plan deletes nothing", types.MapUnknown(environmentObjectType), envMap("prod", "test"), nil},
		{"null state", envMap("prod"), types.MapNull(environmentObjectType), nil},
		{"no change", envMap("prod", "test"), envMap("prod", "test"), nil},
		{"one removed", envMap("prod"), envMap("prod", "test"), []string{"test"}},
		{"rename", envMap("staging", "prod"), envMap("prod", "test"), []string{"test"}},
		{"empty plan removes all, sorted", envMap(), envMap("test", "prod"), []string{"prod", "test"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tt.want, removedEnvKeys(tt.plan, tt.state))
		})
	}
}

// TestProjectReadIntoModel_Environments: a null prior environments value
// (the attribute is omitted, so the environments are unmanaged) stays null
// on Read even though the project has environments, while an empty prior
// (import, or `environments = {}`) captures every environment.
func TestProjectReadIntoModel_Environments(t *testing.T) {
	t.Parallel()

	client, ts := createTestClientWithServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v2/projects/proj":
			_, _ = w.Write([]byte(`{"_id":"p1","key":"proj","name":"Project","tags":[],"includeInSnippetByDefault":false,"_links":{}}`))
		case "/api/v2/projects/proj/environments":
			_, _ = w.Write([]byte(`{"totalCount":1,"items":[{"_id":"e1","key":"prod","name":"Production","color":"417505","apiKey":"sdk-1","mobileKey":"mob-1","defaultTtl":0,"secureMode":false,"defaultTrackEvents":false,"requireComments":false,"confirmChanges":false,"tags":[],"critical":false,"_links":{},"_pubnub":{"channel":"c","cipherKey":"k"},"_source":{}}],"_links":{}}`))
		default:
			http.NotFound(w, r)
		}
	})
	t.Cleanup(ts.Close)
	r := &ProjectResource{client: client}

	read := func(t *testing.T, prior types.Map) ProjectResourceModel {
		t.Helper()
		data := ProjectResourceModel{
			Key:                           types.StringValue("proj"),
			Tags:                          types.SetNull(types.StringType),
			DefaultClientSideAvailability: types.ObjectNull(projectCSAAttrTypes),
			Environments:                  prior,
		}
		var diags diag.Diagnostics
		r.readIntoModel(context.Background(), "proj", &data, &diags)
		require.False(t, diags.HasError(), diags)
		require.Equal(t, "proj", data.ID.ValueString())
		return data
	}

	t.Run("null prior stays null", func(t *testing.T) {
		data := read(t, types.MapNull(environmentObjectType))
		require.True(t, data.Environments.IsNull(), "expected null environments, got %s", data.Environments)
	})

	t.Run("empty prior captures every environment", func(t *testing.T) {
		data := read(t, types.MapValueMust(environmentObjectType, map[string]attr.Value{}))
		require.False(t, data.Environments.IsNull())
		require.Contains(t, data.Environments.Elements(), "prod")
		require.Len(t, data.Environments.Elements(), 1)
	})
}

// TestEnvironmentPatchFromModels_FreshlyPosted: an environment that was just
// POSTed (with the project, or on its own) carries its full shape already,
// so the follow-up PATCH is limited to approval_settings — and is empty when
// none are configured. An environment adopted from LaunchDarkly (not freshly
// posted) still gets the full reconciliation patch.
func TestEnvironmentPatchFromModels_FreshlyPosted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	var noApprovals environmentModel
	require.False(t, testEnvPlanObject(t, "prod", []string{"prod"}, types.ObjectNull(frameworkApprovalSettingsObjectAttrTypes)).As(ctx, &noApprovals, basetypes.ObjectAsOptions{}).HasError())
	var withApprovals environmentModel
	require.False(t, testEnvPlanObject(t, "prod", []string{"prod"}, testApprovalSettingsObject()).As(ctx, &withApprovals, basetypes.ObjectAsOptions{}).HasError())

	t.Run("freshly posted without approvals patches nothing", func(t *testing.T) {
		t.Parallel()
		ops, diags := environmentPatchFromModels(ctx, environmentModel{}, false, noApprovals, true)
		require.False(t, diags.HasError(), diags)
		require.Empty(t, ops)
	})

	t.Run("freshly posted with approvals patches only approvalSettings", func(t *testing.T) {
		t.Parallel()
		ops, diags := environmentPatchFromModels(ctx, environmentModel{}, false, withApprovals, true)
		require.False(t, diags.HasError(), diags)
		require.NotEmpty(t, ops)
		for _, p := range patchPaths(ops) {
			require.True(t, strings.HasPrefix(p, "/approvalSettings/"), "unexpected non-approval patch %q on a freshly posted environment", p)
		}
	})

	t.Run("freshly posted ignores stale prior approval state", func(t *testing.T) {
		t.Parallel()
		// State remembers approvals on an env that was deleted out of band and
		// has just been recreated: no removal patch must be emitted against
		// the brand-new environment.
		ops, diags := environmentPatchFromModels(ctx, withApprovals, true, noApprovals, true)
		require.False(t, diags.HasError(), diags)
		require.Empty(t, ops)
	})

	t.Run("adopted environment gets the full reconciliation patch", func(t *testing.T) {
		t.Parallel()
		ops, diags := environmentPatchFromModels(ctx, environmentModel{}, false, noApprovals, false)
		require.False(t, diags.HasError(), diags)
		require.Subset(t, patchPaths(ops), []string{
			"/name", "/color", "/defaultTtl", "/secureMode", "/defaultTrackEvents",
			"/requireComments", "/confirmChanges", "/critical", "/tags",
		})
	})
}
