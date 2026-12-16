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
	assert.False(t, isProjectEnvironmentDeletedOutsideResource(true, false), "live env not yet in state is patched")
	assert.False(t, isProjectEnvironmentDeletedOutsideResource(false, false), "env new to the plan is created")
	assert.True(t, isProjectEnvironmentDeletedOutsideResource(false, true), "env only in prior state is skipped")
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

	got, diags := keepPlannedEnvironments(read, planned, []string{"gone"})
	require.False(t, diags.HasError(), "%v", diags)
	assert.True(t, got.Equal(planned), "new state must equal the plan")

	same, diags := keepPlannedEnvironments(read, planned, nil)
	require.False(t, diags.HasError(), "%v", diags)
	assert.True(t, same.Equal(read), "no skipped keys leaves the read-back map unchanged")
}
