package launchdarkly

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	ldapi "github.com/launchdarkly/api-client-go/v25"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests cover a project whose planned environments map holds an environment LaunchDarkly no longer returns.
// That happens when ignore_changes = [environments] makes the plan equal prior state and a separate
// launchdarkly_environment resource for that environment is destroyed earlier in the same apply. Update used to POST
// the environment again (new SDK keys), and the apply then failed with "inconsistent result after apply".

const staleEnvTestProjectKey = "stale-env-proj"

func testLiveEnvironment(key string) ldapi.Environment {
	return *ldapi.NewEnvironment(map[string]ldapi.Link{}, "id-"+key, key, "Production", "sdk-"+key, "mob-"+key,
		"ff0000", 15, true, true, true, true, []string{}, true)
}

// staleEnvStub is a fake LaunchDarkly API serving one project with a list of live environments. It records every
// write the provider sends.
type staleEnvStub struct {
	mu       sync.Mutex
	liveEnvs []ldapi.Environment
	writes   []string // "METHOD path"
}

func (s *staleEnvStub) handler(t *testing.T) http.HandlerFunc {
	projectPath := "/api/v2/projects/" + staleEnvTestProjectKey
	envsPath := projectPath + "/environments"
	return func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodGet {
			s.writes = append(s.writes, r.Method+" "+r.URL.Path)
		}
		envKey := strings.TrimPrefix(r.URL.Path, envsPath+"/")
		switch {
		case r.URL.Path == projectPath && r.Method == http.MethodPatch:
			mustWriteJSON(w, ldapi.NewProjectRep(map[string]ldapi.Link{}, "proj-id", staleEnvTestProjectKey, false,
				"Project", []string{"t"}, s.liveEnvs))
		case r.URL.Path == projectPath && r.Method == http.MethodGet:
			mustWriteJSON(w, ldapi.NewProject(map[string]ldapi.Link{}, "proj-id", staleEnvTestProjectKey, false, "Project", []string{"t"}))
		case r.URL.Path == envsPath && r.Method == http.MethodGet:
			envs := ldapi.NewEnvironments(s.liveEnvs)
			envs.SetTotalCount(int32(len(s.liveEnvs)))
			mustWriteJSON(w, envs)
		case r.URL.Path == envsPath && r.Method == http.MethodPost:
			var post ldapi.EnvironmentPost
			if err := json.NewDecoder(r.Body).Decode(&post); err != nil {
				t.Errorf("decode environment POST: %v", err)
			}
			env := testLiveEnvironment(post.Key)
			s.liveEnvs = append(s.liveEnvs, env)
			w.WriteHeader(http.StatusCreated)
			mustWriteJSON(w, env)
		case strings.HasPrefix(r.URL.Path, envsPath+"/") && (r.Method == http.MethodPatch || r.Method == http.MethodDelete):
			for i, env := range s.liveEnvs {
				if env.Key != envKey {
					continue
				}
				if r.Method == http.MethodDelete {
					s.liveEnvs = append(s.liveEnvs[:i], s.liveEnvs[i+1:]...)
					w.WriteHeader(http.StatusNoContent)
					return
				}
				mustWriteJSON(w, env)
				return
			}
			w.WriteHeader(http.StatusNotFound)
			mustWriteJSON(w, map[string]string{"code": "not_found", "message": "Unknown environment"})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

func (s *staleEnvStub) recordedWrites() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.writes...)
}

func newStaleEnvProjectResource(t *testing.T, liveKeys ...string) (*staleEnvStub, *ProjectResource) {
	t.Helper()
	stub := &staleEnvStub{}
	for _, k := range liveKeys {
		stub.liveEnvs = append(stub.liveEnvs, testLiveEnvironment(k))
	}
	client, ts := createTestClientWithServer(t, stub.handler(t))
	t.Cleanup(ts.Close)
	return stub, &ProjectResource{client: client}
}

// testStateEnvObject is a state-shaped environment element: SDK keys known, unlike the plan-shaped testEnvPlanObject.
func testStateEnvObject(t *testing.T, key string) types.Object {
	t.Helper()
	attrs := testEnvPlanObject(t, key, nil, types.ObjectNull(frameworkApprovalSettingsObjectAttrTypes)).Attributes()
	attrs[API_KEY] = types.StringValue("sdk-" + key)
	attrs[MOBILE_KEY] = types.StringValue("mob-" + key)
	attrs[CLIENT_SIDE_ID] = types.StringValue("id-" + key)
	return types.ObjectValueMust(environmentAttrTypes, attrs)
}

func testProjectModel(t *testing.T, tags []string, envKeys ...string) ProjectResourceModel {
	t.Helper()
	tagVals := make([]attr.Value, 0, len(tags))
	for _, tag := range tags {
		tagVals = append(tagVals, types.StringValue(tag))
	}
	envs := make(map[string]attr.Value, len(envKeys))
	for _, k := range envKeys {
		envs[k] = testStateEnvObject(t, k)
	}
	return ProjectResourceModel{
		Key:                                  types.StringValue(staleEnvTestProjectKey),
		Name:                                 types.StringValue("Project"),
		Tags:                                 types.SetValueMust(types.StringType, tagVals),
		DefaultClientSideAvailability:        types.ObjectNull(projectCSAAttrTypes),
		RequireViewAssociationForNewFlags:    types.BoolValue(false),
		RequireViewAssociationForNewSegments: types.BoolValue(false),
		Environments:                         types.MapValueMust(environmentObjectType, envs),
	}
}

func TestIsProjectEnvironmentDeletedOutsideResource(t *testing.T) {
	t.Parallel()
	assert.False(t, isProjectEnvironmentDeletedOutsideResource(true, true), "live env is patched")
	assert.False(t, isProjectEnvironmentDeletedOutsideResource(true, false), "live env changed or not yet in state is patched")
	assert.False(t, isProjectEnvironmentDeletedOutsideResource(false, false), "env new to the plan, or changed by it, is created")
	assert.True(t, isProjectEnvironmentDeletedOutsideResource(false, true), "env unchanged from prior state is skipped")
}

// withEnvAttr returns a copy of env with one attribute replaced.
func withEnvAttr(t *testing.T, env types.Object, name string, v attr.Value) types.Object {
	t.Helper()
	attrs := env.Attributes()
	out := make(map[string]attr.Value, len(attrs))
	for k, a := range attrs {
		out[k] = a
	}
	out[name] = v
	return types.ObjectValueMust(environmentAttrTypes, out)
}

func testEnvModel(t *testing.T, obj types.Object) environmentModel {
	t.Helper()
	var m environmentModel
	diags := obj.As(context.Background(), &m, basetypes.ObjectAsOptions{})
	require.False(t, diags.HasError(), "%v", diags)
	return m
}

func TestEnvironmentUnchangedFromPriorState(t *testing.T) {
	t.Parallel()
	base := testStateEnvObject(t, "b")
	tags := func(v ...string) types.Set {
		vals := make([]attr.Value, 0, len(v))
		for _, tag := range v {
			vals = append(vals, types.StringValue(tag))
		}
		return types.SetValueMust(types.StringType, vals)
	}
	tests := []struct {
		name  string
		attr  string
		value attr.Value
		want  bool
	}{
		{"computed api_key is not compared", API_KEY, types.StringUnknown(), true},
		{"computed mobile_key is not compared", MOBILE_KEY, types.StringValue("other"), true},
		{"computed client_side_id is not compared", CLIENT_SIDE_ID, types.StringValue("other"), true},
		{"config-only exclude_keys_from_state is not compared", EXCLUDE_KEYS_FROM_STATE, types.BoolValue(true), true},
		{"name", NAME, types.StringValue("Other"), false},
		{"color", COLOR, types.StringValue("00ff00"), false},
		{"default_ttl", DEFAULT_TTL, types.Int64Value(5), false},
		{"secure_mode", SECURE_MODE, types.BoolValue(false), false},
		{"default_track_events", DEFAULT_TRACK_EVENTS, types.BoolValue(false), false},
		{"require_comments", REQUIRE_COMMENTS, types.BoolValue(false), false},
		{"confirm_changes", CONFIRM_CHANGES, types.BoolValue(false), false},
		{"critical", CRITICAL, types.BoolValue(false), false},
		{"tags", TAGS, tags("x"), false},
		{"approval_settings", APPROVAL_SETTINGS, testApprovalSettingsObject(), false},
	}
	assert.True(t, environmentUnchangedFromPriorState(testEnvModel(t, base), testEnvModel(t, base)), "identical")
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			planned := withEnvAttr(t, base, tt.attr, tt.value)
			assert.Equal(t, tt.want, environmentUnchangedFromPriorState(testEnvModel(t, base), testEnvModel(t, planned)))
		})
	}
	t.Run("tags compared as a set", func(t *testing.T) {
		prior := withEnvAttr(t, base, TAGS, tags("x", "y"))
		planned := withEnvAttr(t, base, TAGS, tags("y", "x"))
		assert.True(t, environmentUnchangedFromPriorState(testEnvModel(t, prior), testEnvModel(t, planned)))
	})
}

// The ignore_changes flow: plan environments == prior state, one of them destroyed earlier in the apply. The project
// change must go through, the destroyed environment must not be POSTed, and Update must report it as skipped.
func TestApplyProjectUpdates_doesNotRecreateEnvironmentOnlyInPriorState(t *testing.T) {
	t.Parallel()
	stub, r := newStaleEnvProjectResource(t, "keep")
	state := testProjectModel(t, []string{"t"}, "keep", "gone")
	plan := testProjectModel(t, []string{"t", "new-tag"}, "keep", "gone")

	diags, stale := r.applyProjectUpdates(context.Background(), staleEnvTestProjectKey, plan, state, false)
	require.False(t, diags.HasError(), "%v", diags)

	assert.Equal(t, []string{"gone"}, stale)
	assert.Equal(t, 1, diags.WarningsCount())
	writes := stub.recordedWrites()
	assert.Contains(t, writes, "PATCH /api/v2/projects/"+staleEnvTestProjectKey, "the project change still goes through")
	for _, w := range writes {
		assert.NotContains(t, w, "/environments/gone", "no PATCH or DELETE for the stale key")
		assert.NotEqual(t, "POST /api/v2/projects/"+staleEnvTestProjectKey+"/environments", w, "no environment POST")
	}
}

// An environment in prior state that is gone from LaunchDarkly is skipped only when the plan left it unchanged. When
// the plan changes it, including when a config change moves another environment's settings onto its key, the plan
// shows that key being written, so it is created; skipping it while deleting the removed key would lose an
// environment the plan kept.
func TestApplyProjectUpdates_createsStaleKeyWhenPlanChangesIt(t *testing.T) {
	t.Parallel()
	envsPath := "/api/v2/projects/" + staleEnvTestProjectKey + "/environments"
	countPosts := func(writes []string) int {
		n := 0
		for _, w := range writes {
			if w == "POST "+envsPath {
				n++
			}
		}
		return n
	}

	t.Run("live environment moved onto the stale key", func(t *testing.T) {
		t.Parallel()
		stub, r := newStaleEnvProjectResource(t, "a")
		state := testProjectModel(t, []string{"t"}, "a", "b")
		state.Environments = types.MapValueMust(environmentObjectType, map[string]attr.Value{
			"a": withEnvAttr(t, testStateEnvObject(t, "a"), NAME, types.StringValue("A")),
			"b": withEnvAttr(t, testStateEnvObject(t, "b"), NAME, types.StringValue("B")),
		})
		plan := testProjectModel(t, []string{"t"})
		// The config dropped "a" and gave "b" a's settings. markEnvSecretsUnknown keeps b's prior SDK keys.
		plan.Environments = types.MapValueMust(environmentObjectType, map[string]attr.Value{
			"b": withEnvAttr(t, testStateEnvObject(t, "b"), NAME, types.StringValue("A")),
		})

		diags, stale := r.applyProjectUpdates(context.Background(), staleEnvTestProjectKey, plan, state, false)
		require.False(t, diags.HasError(), "%v", diags)

		assert.Empty(t, stale)
		writes := stub.recordedWrites()
		assert.Equal(t, 1, countPosts(writes), "b must be created")
		assert.Contains(t, writes, "DELETE "+envsPath+"/a", "a was removed from the plan")
		assert.Equal(t, 1, diags.WarningsCount(), "the re-created environment is reported")
	})

	t.Run("stale environment changed in the plan", func(t *testing.T) {
		t.Parallel()
		stub, r := newStaleEnvProjectResource(t, "keep")
		state := testProjectModel(t, []string{"t"}, "keep", "gone")
		plan := testProjectModel(t, []string{"t"}, "keep")
		planEnvs := plan.Environments.Elements()
		planEnvs["gone"] = withEnvAttr(t, testStateEnvObject(t, "gone"), COLOR, types.StringValue("00ff00"))
		plan.Environments = types.MapValueMust(environmentObjectType, planEnvs)

		diags, stale := r.applyProjectUpdates(context.Background(), staleEnvTestProjectKey, plan, state, false)
		require.False(t, diags.HasError(), "%v", diags)

		assert.Empty(t, stale)
		assert.Equal(t, 1, countPosts(stub.recordedWrites()))
		assert.Equal(t, 1, diags.WarningsCount())
	})

	t.Run("stale environment unchanged while another environment is added", func(t *testing.T) {
		t.Parallel()
		stub, r := newStaleEnvProjectResource(t, "keep")
		state := testProjectModel(t, []string{"t"}, "keep", "gone")
		plan := testProjectModel(t, []string{"t"}, "keep", "gone", "added")

		diags, stale := r.applyProjectUpdates(context.Background(), staleEnvTestProjectKey, plan, state, false)
		require.False(t, diags.HasError(), "%v", diags)

		assert.Equal(t, []string{"gone"}, stale)
		assert.Equal(t, 1, countPosts(stub.recordedWrites()), "only the added environment is created")
		assert.Equal(t, 1, diags.WarningsCount(), "only the skip is reported")
	})
}

// Guard against over-correcting: an environment the plan adds (not live, not in prior state) is still created.
func TestApplyProjectUpdates_createsEnvironmentNewToPlan(t *testing.T) {
	t.Parallel()
	stub, r := newStaleEnvProjectResource(t, "keep")
	state := testProjectModel(t, []string{"t"}, "keep")
	plan := testProjectModel(t, []string{"t"}, "keep", "added")

	diags, stale := r.applyProjectUpdates(context.Background(), staleEnvTestProjectKey, plan, state, false)
	require.False(t, diags.HasError(), "%v", diags)

	assert.Empty(t, stale)
	assert.Zero(t, diags.WarningsCount())
	assert.Contains(t, stub.recordedWrites(), "POST /api/v2/projects/"+staleEnvTestProjectKey+"/environments")
}

// Removing an environment from the map deletes it, unless it is already gone, which used to fail with a 404.
func TestApplyProjectUpdates_skipsDeleteOfEnvironmentAlreadyGone(t *testing.T) {
	t.Parallel()
	stub, r := newStaleEnvProjectResource(t, "keep", "remove-me")
	state := testProjectModel(t, []string{"t"}, "keep", "remove-me", "gone")
	plan := testProjectModel(t, []string{"t"}, "keep")

	diags, _ := r.applyProjectUpdates(context.Background(), staleEnvTestProjectKey, plan, state, false)
	require.False(t, diags.HasError(), "%v", diags)

	writes := stub.recordedWrites()
	assert.Contains(t, writes, "DELETE /api/v2/projects/"+staleEnvTestProjectKey+"/environments/remove-me")
	assert.NotContains(t, writes, "DELETE /api/v2/projects/"+staleEnvTestProjectKey+"/environments/gone")
}

// The skipped environment must stay in the new state exactly as planned, or Terraform rejects the apply.
func TestKeepPlannedEnvironments(t *testing.T) {
	t.Parallel()
	read := testProjectModel(t, nil, "keep").Environments
	planned := testProjectModel(t, nil, "keep", "gone").Environments

	got, diags := keepPlannedEnvironments(context.Background(), read, planned, planned, []string{"gone"})
	require.False(t, diags.HasError(), "%v", diags)
	assert.True(t, got.Equal(planned), "new state must equal the plan")

	same, diags := keepPlannedEnvironments(context.Background(), read, planned, planned, nil)
	require.False(t, diags.HasError(), "%v", diags)
	assert.True(t, same.Equal(read), "no skipped keys leaves the read-back map unchanged")
}

func withApprovalAttrs(t *testing.T, approval types.Object, overrides map[string]attr.Value) types.Object {
	t.Helper()
	attrs := approval.Attributes()
	out := make(map[string]attr.Value, len(attrs))
	for k, a := range attrs {
		out[k] = a
	}
	for k, v := range overrides {
		out[k] = v
	}
	return types.ObjectValueMust(frameworkApprovalSettingsObjectAttrTypes, out)
}

// When environments is planned from config and the project has another change, the framework marks the
// Optional+Computed attributes the config omits as unknown. Those must not read as a change, or an environment
// deleted outside the resource is re-created.
func TestEnvironmentUnchangedFromPriorState_unknownPlannedValues(t *testing.T) {
	t.Parallel()
	prior := withEnvAttr(t, testStateEnvObject(t, "b"), APPROVAL_SETTINGS, testApprovalSettingsObject())
	unknownComputed := map[string]attr.Value{
		REQUIRED_APPROVAL_TAGS: types.ListUnknown(types.StringType),
		SERVICE_KIND:           types.StringUnknown(),
		SERVICE_CONFIG:         types.MapUnknown(types.StringType),
	}

	t.Run("unknown computed approval attributes are unchanged", func(t *testing.T) {
		planned := withEnvAttr(t, prior, APPROVAL_SETTINGS, withApprovalAttrs(t, testApprovalSettingsObject(), unknownComputed))
		assert.True(t, environmentUnchangedFromPriorState(testEnvModel(t, prior), testEnvModel(t, planned)))
	})
	t.Run("a known approval attribute that differs is still a change", func(t *testing.T) {
		overrides := map[string]attr.Value{MIN_NUM_APPROVALS: types.Int64Value(5)}
		for k, v := range unknownComputed {
			overrides[k] = v
		}
		planned := withEnvAttr(t, prior, APPROVAL_SETTINGS, withApprovalAttrs(t, testApprovalSettingsObject(), overrides))
		assert.False(t, environmentUnchangedFromPriorState(testEnvModel(t, prior), testEnvModel(t, planned)))
	})
	t.Run("wholly unknown approval_settings is unchanged", func(t *testing.T) {
		planned := withEnvAttr(t, prior, APPROVAL_SETTINGS, types.ObjectUnknown(frameworkApprovalSettingsObjectAttrTypes))
		assert.True(t, environmentUnchangedFromPriorState(testEnvModel(t, prior), testEnvModel(t, planned)))
	})
	t.Run("approval_settings added where prior had none is a change", func(t *testing.T) {
		noApproval := testStateEnvObject(t, "b")
		planned := withEnvAttr(t, noApproval, APPROVAL_SETTINGS, withApprovalAttrs(t, testApprovalSettingsObject(), unknownComputed))
		assert.False(t, environmentUnchangedFromPriorState(testEnvModel(t, noApproval), testEnvModel(t, planned)))
	})
	t.Run("approval_settings removed is a change", func(t *testing.T) {
		planned := withEnvAttr(t, prior, APPROVAL_SETTINGS, types.ObjectNull(frameworkApprovalSettingsObjectAttrTypes))
		assert.False(t, environmentUnchangedFromPriorState(testEnvModel(t, prior), testEnvModel(t, planned)))
	})
}

// A skipped environment's planned element can hold unknowns: api_key and mobile_key after exclude_keys_from_state is
// turned off (state held null), and omitted Optional+Computed attributes. State must not hold unknown values.
func TestKeepPlannedEnvironments_resolvesUnknownPlannedValues(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	priorGone := testStateEnvObject(t, "gone")
	priorGone = withEnvAttr(t, priorGone, EXCLUDE_KEYS_FROM_STATE, types.BoolValue(true))
	priorGone = withEnvAttr(t, priorGone, API_KEY, types.StringNull())
	priorGone = withEnvAttr(t, priorGone, MOBILE_KEY, types.StringNull())
	priorGone = withEnvAttr(t, priorGone, APPROVAL_SETTINGS, testApprovalSettingsObject())

	plannedGone := withEnvAttr(t, priorGone, EXCLUDE_KEYS_FROM_STATE, types.BoolValue(false))
	plannedGone = withEnvAttr(t, plannedGone, API_KEY, types.StringUnknown())
	plannedGone = withEnvAttr(t, plannedGone, MOBILE_KEY, types.StringUnknown())
	plannedGone = withEnvAttr(t, plannedGone, APPROVAL_SETTINGS, withApprovalAttrs(t, testApprovalSettingsObject(), map[string]attr.Value{
		SERVICE_KIND:   types.StringUnknown(),
		SERVICE_CONFIG: types.MapUnknown(types.StringType),
	}))

	keep := testStateEnvObject(t, "keep")
	read := types.MapValueMust(environmentObjectType, map[string]attr.Value{"keep": keep})
	prior := types.MapValueMust(environmentObjectType, map[string]attr.Value{"keep": keep, "gone": priorGone})
	planned := types.MapValueMust(environmentObjectType, map[string]attr.Value{"keep": keep, "gone": plannedGone})

	got, diags := keepPlannedEnvironments(ctx, read, planned, prior, []string{"gone"})
	require.False(t, diags.HasError(), "%v", diags)

	tfValue, err := got.ToTerraformValue(ctx)
	require.NoError(t, err)
	assert.True(t, tfValue.IsFullyKnown(), "state must not hold unknown values")

	gone := got.Elements()["gone"].(basetypes.ObjectValue).Attributes()
	assert.True(t, gone[API_KEY].IsNull(), "unknown api_key with null prior resolves to null")
	assert.True(t, gone[MOBILE_KEY].IsNull(), "unknown mobile_key with null prior resolves to null")
	assert.True(t, gone[EXCLUDE_KEYS_FROM_STATE].Equal(types.BoolValue(false)), "known planned values are kept")
	assert.True(t, gone[CLIENT_SIDE_ID].Equal(types.StringValue("id-gone")), "known planned values are kept")

	priorApproval := priorGone.Attributes()[APPROVAL_SETTINGS].(basetypes.ObjectValue).Attributes()
	gotApproval := gone[APPROVAL_SETTINGS].(basetypes.ObjectValue).Attributes()
	assert.True(t, gotApproval[SERVICE_KIND].Equal(priorApproval[SERVICE_KIND]), "unknown nested value takes the known prior value")
	assert.True(t, gotApproval[SERVICE_CONFIG].Equal(priorApproval[SERVICE_CONFIG]), "unknown nested value takes the known prior value")

	t.Run("unknown with no prior element resolves to null", func(t *testing.T) {
		got, diags := keepPlannedEnvironments(ctx, read, planned, types.MapNull(environmentObjectType), []string{"gone"})
		require.False(t, diags.HasError(), "%v", diags)
		tfValue, err := got.ToTerraformValue(ctx)
		require.NoError(t, err)
		assert.True(t, tfValue.IsFullyKnown())
		approval := got.Elements()["gone"].(basetypes.ObjectValue).Attributes()[APPROVAL_SETTINGS].(basetypes.ObjectValue).Attributes()
		assert.True(t, approval[SERVICE_KIND].IsNull())
	})
}
