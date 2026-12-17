package launchdarkly

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-sdk/v2/diag"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"github.com/hashicorp/terraform-plugin-sdk/v2/terraform"
	ldapi "github.com/launchdarkly/api-client-go/v22"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests cover a project whose state lists an environment that LaunchDarkly no longer returns. That happens when
// the environment is deleted outside the project resource, typically by destroying a separate launchdarkly_environment
// resource while the project uses ignore_changes = [environments]. Older provider versions kept the stale key as an
// all-null element that refresh never cleared, then POSTed an environment with key "" on the next project update, or
// silently re-created a just-destroyed environment with new SDK keys.

const staleEnvTestProjectKey = "stale-env-proj"

func testLiveEnvironment(key string) ldapi.Environment {
	return *ldapi.NewEnvironment(map[string]ldapi.Link{}, "id-"+key, key, "name "+key, "sdk-"+key, "mob-"+key,
		"000000", 0, false, false, false, false, []string{}, true)
}

func testEnvironmentRaw(key string) map[string]interface{} {
	return map[string]interface{}{KEY: key, NAME: "name " + key, COLOR: "000000"}
}

// staleEnvStub is a fake LaunchDarkly API that serves one project with a fixed list of live environments and records
// every write the provider sends.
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
		switch {
		case r.URL.Path == projectPath && r.Method == http.MethodPatch:
			mustWriteJSON(w, ldapi.NewProjectRep(map[string]ldapi.Link{}, "proj-id", staleEnvTestProjectKey, false, "Project",
				[]string{"t"}, s.liveEnvs))
		case r.URL.Path == projectPath && r.Method == http.MethodGet:
			p := ldapi.NewProject(map[string]ldapi.Link{}, "proj-id", staleEnvTestProjectKey, false, "Project", []string{"t"})
			csa := ldapi.NewClientSideAvailability()
			csa.SetUsingEnvironmentId(false)
			csa.SetUsingMobileKey(true)
			p.DefaultClientSideAvailability = csa
			mustWriteJSON(w, p)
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
		case strings.HasPrefix(r.URL.Path, envsPath+"/") && r.Method == http.MethodPatch:
			envKey := strings.TrimPrefix(r.URL.Path, envsPath+"/")
			for _, env := range s.liveEnvs {
				if env.Key == envKey {
					mustWriteJSON(w, env)
					return
				}
			}
			w.WriteHeader(http.StatusNotFound)
			mustWriteJSON(w, map[string]string{"code": "not_found", "message": "Unknown environment"})
		case strings.HasPrefix(r.URL.Path, envsPath+"/") && r.Method == http.MethodDelete:
			envKey := strings.TrimPrefix(r.URL.Path, envsPath+"/")
			for i, env := range s.liveEnvs {
				if env.Key == envKey {
					s.liveEnvs = append(s.liveEnvs[:i], s.liveEnvs[i+1:]...)
					w.WriteHeader(http.StatusNoContent)
					return
				}
			}
			w.WriteHeader(http.StatusNotFound)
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

func newStaleEnvStub(t *testing.T, liveKeys ...string) (*staleEnvStub, *Client) {
	t.Helper()
	stub := &staleEnvStub{}
	for _, k := range liveKeys {
		stub.liveEnvs = append(stub.liveEnvs, testLiveEnvironment(k))
	}
	client, ts := createTestClientWithServer(t, stub.handler(t))
	t.Cleanup(ts.Close)
	return stub, client
}

func projectRaw(tags []string, envs ...map[string]interface{}) map[string]interface{} {
	envList := make([]interface{}, 0, len(envs))
	for _, e := range envs {
		envList = append(envList, e)
	}
	tagList := make([]interface{}, 0, len(tags))
	for _, tag := range tags {
		tagList = append(tagList, tag)
	}
	return map[string]interface{}{
		KEY:          staleEnvTestProjectKey,
		NAME:         "Project",
		TAGS:         tagList,
		ENVIRONMENTS: envList,
	}
}

// projectUpdateData builds the ResourceData Terraform hands to Update: prior state from priorRaw, planned values from
// plannedRaw. Passing the same environments in both mirrors ignore_changes = [environments].
func projectUpdateData(t *testing.T, priorRaw, plannedRaw map[string]interface{}) *schema.ResourceData {
	t.Helper()
	sm := schema.InternalMap(resourceProject().Schema)
	prior := schema.TestResourceDataRaw(t, resourceProject().Schema, priorRaw)
	prior.SetId(staleEnvTestProjectKey)
	state := prior.State()
	diff, err := sm.Diff(context.Background(), state, terraform.NewResourceConfigRaw(plannedRaw), nil, nil, true)
	require.NoError(t, err)
	d, err := sm.Data(state, diff)
	require.NoError(t, err)
	return d
}

func stateEnvKeys(t *testing.T, d *schema.ResourceData) []string {
	t.Helper()
	return rawEnvironmentConfigsToKeyList(getOptionalInterfaceSlice(d, ENVIRONMENTS))
}

func warningSummaries(diags diag.Diagnostics) []string {
	var out []string
	for _, d := range diags {
		if d.Severity == diag.Warning {
			out = append(out, d.Summary)
		}
	}
	return out
}

func TestProjectEnvironmentsForState(t *testing.T) {
	live := []ldapi.Environment{testLiveEnvironment("b"), testLiveEnvironment("a"), testLiveEnvironment("c")}
	tests := []struct {
		name      string
		priorKeys []string
		want      []string
	}{
		{"no prior state (import) keeps API order", nil, []string{"b", "a", "c"}},
		{"prior order wins, untracked live envs follow", []string{"a", "b"}, []string{"a", "b", "c"}},
		{"key deleted outside the resource is dropped", []string{"a", "gone", "b"}, []string{"a", "b", "c"}},
		{"empty element from older versions is dropped", []string{"a", ""}, []string{"a", "b", "c"}},
		{"duplicate prior keys are written once", []string{"a", "a"}, []string{"a", "b", "c"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := projectEnvironmentsForState(tt.priorKeys, live)
			require.Len(t, got, len(tt.want))
			for i, env := range got {
				envData, ok := env.(envResourceData)
				require.True(t, ok, "element %d is %T, want envResourceData (never nil)", i, env)
				assert.Equal(t, tt.want[i], envData[KEY])
			}
		})
	}
}

func TestPlanProjectEnvironmentAction(t *testing.T) {
	tests := []struct {
		name                    string
		envKey                  string
		existsLive              bool
		unchangedFromPriorState bool
		want                    projectEnvironmentAction
	}{
		{"live env is patched", "a", true, true, projectEnvironmentPatch},
		{"live env changed or not yet in state is patched (adopted)", "a", true, false, projectEnvironmentPatch},
		{"env new to config, or changed by the plan, and not live is created", "a", false, false, projectEnvironmentCreate},
		{"env unchanged from prior state and not live is not re-created", "a", false, true, projectEnvironmentSkip},
		{"empty key is never sent", "", false, true, projectEnvironmentSkip},
		{"empty key is never sent even if new", "", false, false, projectEnvironmentSkip},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, planProjectEnvironmentAction(tt.envKey, tt.existsLive, tt.unchangedFromPriorState))
		})
	}
}

func TestProjectEnvironmentUnchanged(t *testing.T) {
	tagSet := func(tags ...string) *schema.Set {
		s := schema.NewSet(schema.HashString, nil)
		for _, tag := range tags {
			s.Add(tag)
		}
		return s
	}
	approval := func(minApprovals int) []interface{} {
		return []interface{}{map[string]interface{}{REQUIRED: true, MIN_NUM_APPROVALS: minApprovals, REQUIRED_APPROVAL_TAGS: []interface{}{}}}
	}
	base := func() map[string]interface{} {
		return map[string]interface{}{
			KEY: "b", NAME: "B", COLOR: "000000", DEFAULT_TTL: 0, SECURE_MODE: false, DEFAULT_TRACK_EVENTS: false,
			REQUIRE_COMMENTS: false, CONFIRM_CHANGES: false, CRITICAL: false, TAGS: tagSet("x", "y"),
			APPROVAL_SETTINGS: approval(1),
			API_KEY:           "sdk-b", MOBILE_KEY: "mob-b", CLIENT_SIDE_ID: "id-b",
		}
	}
	with := func(k string, v interface{}) map[string]interface{} {
		m := base()
		m[k] = v
		return m
	}

	tests := []struct {
		name    string
		planned map[string]interface{}
		want    bool
	}{
		{"identical", base(), true},
		{"computed SDK keys are not compared", with(API_KEY, ""), true},
		{"computed mobile key is not compared", with(MOBILE_KEY, "other"), true},
		{"computed client-side ID is not compared", with(CLIENT_SIDE_ID, "other"), true},
		{"tags compared as a set", with(TAGS, tagSet("y", "x")), true},
		{"name", with(NAME, "A"), false},
		{"color", with(COLOR, "ffffff"), false},
		{"default_ttl", with(DEFAULT_TTL, 5), false},
		{"secure_mode", with(SECURE_MODE, true), false},
		{"default_track_events", with(DEFAULT_TRACK_EVENTS, true), false},
		{"require_comments", with(REQUIRE_COMMENTS, true), false},
		{"confirm_changes", with(CONFIRM_CHANGES, true), false},
		{"critical", with(CRITICAL, true), false},
		{"tags", with(TAGS, tagSet("x")), false},
		{"approval_settings", with(APPROVAL_SETTINGS, approval(2)), false},
		{"approval_settings removed", with(APPROVAL_SETTINGS, []interface{}{}), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, projectEnvironmentUnchanged(base(), tt.planned))
		})
	}

	t.Run("unset approval_settings read as nil or empty list are equal", func(t *testing.T) {
		prior := with(APPROVAL_SETTINGS, nil)
		assert.True(t, projectEnvironmentUnchanged(prior, with(APPROVAL_SETTINGS, []interface{}{})))
	})
}

// Refresh after a separate launchdarkly_environment was destroyed: the stale key, and an all-null element left by
// older provider versions, must both drop out of state instead of persisting forever.
func TestProjectRead_dropsEnvironmentsMissingFromAPI(t *testing.T) {
	for name, staleKey := range map[string]string{"deleted key": "gone", "empty element": ""} {
		t.Run(name, func(t *testing.T) {
			_, client := newStaleEnvStub(t, "keep")
			d := schema.TestResourceDataRaw(t, resourceProject().Schema,
				projectRaw(nil, testEnvironmentRaw("keep"), testEnvironmentRaw(staleKey)))
			d.SetId(staleEnvTestProjectKey)

			diags := resourceProjectRead(context.Background(), d, client)
			require.False(t, diags.HasError(), "%v", diags)

			assert.Equal(t, []string{"keep"}, stateEnvKeys(t, d))
			assert.Equal(t, "sdk-keep", d.Get("environments.0.api_key"))
		})
	}
}

// The customer flow: environments are ignored, so the planned list equals prior state, and that list still holds an
// environment deleted outside the project (in the same apply, or left over as an empty element). Changing a project
// attribute must not POST that environment, must not fail, and must leave only live environments in state.
func TestResourceProjectUpdate_doesNotRecreateEnvironmentsOnlyInPriorState(t *testing.T) {
	for name, staleKey := range map[string]string{"destroyed in same apply": "gone", "empty element": ""} {
		t.Run(name, func(t *testing.T) {
			stub, client := newStaleEnvStub(t, "keep")
			envs := []map[string]interface{}{testEnvironmentRaw("keep"), testEnvironmentRaw(staleKey)}
			d := projectUpdateData(t, projectRaw([]string{"t"}, envs...), projectRaw([]string{"t", "new-tag"}, envs...))
			require.True(t, d.HasChange(TAGS))
			require.False(t, d.HasChange(ENVIRONMENTS), "test setup must mirror ignore_changes = [environments]")

			diags := resourceProjectUpdate(context.Background(), d, client)
			require.False(t, diags.HasError(), "%v", diags)

			assert.ElementsMatch(t, []string{
				"PATCH /api/v2/projects/" + staleEnvTestProjectKey,
				"PATCH /api/v2/projects/" + staleEnvTestProjectKey + "/environments/keep",
			}, stub.recordedWrites(), "no environment POST or DELETE for a stale key")
			assert.Len(t, warningSummaries(diags), 1)
			assert.Equal(t, []string{"keep"}, stateEnvKeys(t, d))
		})
	}
}

// An environment in prior state that is gone from LaunchDarkly is skipped only when the plan left it unchanged. When
// the config changes it, or moves a different environment onto its key, the plan shows that key being written, so
// it must be created; skipping it while deleting the old key would lose an environment the plan kept.
func TestResourceProjectUpdate_createsStaleKeyWhenPlanChangesIt(t *testing.T) {
	envsPath := "/api/v2/projects/" + staleEnvTestProjectKey + "/environments"

	t.Run("live environment moved onto the stale key", func(t *testing.T) {
		stub, client := newStaleEnvStub(t, "a")
		moved := testEnvironmentRaw("a")
		moved[KEY] = "b"
		d := projectUpdateData(t,
			projectRaw(nil, testEnvironmentRaw("a"), testEnvironmentRaw("b")),
			projectRaw(nil, moved))

		diags := resourceProjectUpdate(context.Background(), d, client)
		require.False(t, diags.HasError(), "%v", diags)

		writes := stub.recordedWrites()
		assert.Contains(t, writes, "POST "+envsPath, "b must be created")
		assert.Contains(t, writes, "DELETE "+envsPath+"/a", "a was removed from config")
		assert.Empty(t, warningSummaries(diags))
		assert.Equal(t, []string{"b"}, stateEnvKeys(t, d))
	})

	t.Run("stale environment changed in config", func(t *testing.T) {
		stub, client := newStaleEnvStub(t, "keep")
		changed := testEnvironmentRaw("gone")
		changed[NAME] = "renamed"
		d := projectUpdateData(t,
			projectRaw(nil, testEnvironmentRaw("keep"), testEnvironmentRaw("gone")),
			projectRaw(nil, testEnvironmentRaw("keep"), changed))

		diags := resourceProjectUpdate(context.Background(), d, client)
		require.False(t, diags.HasError(), "%v", diags)

		assert.Contains(t, stub.recordedWrites(), "POST "+envsPath)
		assert.Empty(t, warningSummaries(diags))
		assert.ElementsMatch(t, []string{"keep", "gone"}, stateEnvKeys(t, d))
	})

	t.Run("stale environment unchanged while another environment is added", func(t *testing.T) {
		stub, client := newStaleEnvStub(t, "keep")
		d := projectUpdateData(t,
			projectRaw(nil, testEnvironmentRaw("keep"), testEnvironmentRaw("gone")),
			projectRaw(nil, testEnvironmentRaw("keep"), testEnvironmentRaw("gone"), testEnvironmentRaw("added")))

		diags := resourceProjectUpdate(context.Background(), d, client)
		require.False(t, diags.HasError(), "%v", diags)

		var posts int
		for _, w := range stub.recordedWrites() {
			if w == "POST "+envsPath {
				posts++
			}
		}
		assert.Equal(t, 1, posts, "only the added environment is created")
		assert.Len(t, warningSummaries(diags), 1)
		assert.ElementsMatch(t, []string{"keep", "added"}, stateEnvKeys(t, d))
	})
}

// Guard against over-correcting: an environment the plan adds (not live, not in prior state) is still created.
func TestResourceProjectUpdate_createsEnvironmentNewToConfig(t *testing.T) {
	stub, client := newStaleEnvStub(t, "keep")
	d := projectUpdateData(t,
		projectRaw(nil, testEnvironmentRaw("keep")),
		projectRaw(nil, testEnvironmentRaw("keep"), testEnvironmentRaw("added")))

	diags := resourceProjectUpdate(context.Background(), d, client)
	require.False(t, diags.HasError(), "%v", diags)

	assert.Contains(t, stub.recordedWrites(), "POST /api/v2/projects/"+staleEnvTestProjectKey+"/environments")
	assert.Empty(t, warningSummaries(diags))
}

// Removing a nested environment from config deletes it, unless it is already gone, which used to fail with a 404.
func TestResourceProjectUpdate_skipsDeleteOfEnvironmentAlreadyGone(t *testing.T) {
	stub, client := newStaleEnvStub(t, "keep", "remove-me")
	d := projectUpdateData(t,
		projectRaw(nil, testEnvironmentRaw("keep"), testEnvironmentRaw("remove-me"), testEnvironmentRaw("gone")),
		projectRaw(nil, testEnvironmentRaw("keep")))

	diags := resourceProjectUpdate(context.Background(), d, client)
	require.False(t, diags.HasError(), "%v", diags)

	writes := stub.recordedWrites()
	assert.Contains(t, writes, "DELETE /api/v2/projects/"+staleEnvTestProjectKey+"/environments/remove-me")
	assert.NotContains(t, writes, "DELETE /api/v2/projects/"+staleEnvTestProjectKey+"/environments/gone")
}

func TestDuplicateEnvironmentKey(t *testing.T) {
	envs := func(keys ...string) []interface{} {
		out := make([]interface{}, 0, len(keys))
		for _, k := range keys {
			out = append(out, testEnvironmentRaw(k))
		}
		return out
	}
	tests := []struct {
		name    string
		envs    []interface{}
		wantKey string
		wantDup bool
	}{
		{"distinct keys", envs("dev", "staging", "qa"), "", false},
		{"duplicate key", envs("dev", "qa", "qa"), "qa", true},
		{"empty keys are not known yet and never duplicates", envs("", "", "dev"), "", false},
		{"no environments", nil, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			key, dup := duplicateEnvironmentKey(tt.envs)
			assert.Equal(t, tt.wantDup, dup)
			assert.Equal(t, tt.wantKey, key)
		})
	}
}

// With ignore_changes = [environments[1]] and [dev, staging, qa] in config, deleting dev outside Terraform compacts
// state to [staging, qa], so Terraform plans [dev, qa, qa]. Applying that would create dev and delete the
// still-configured staging; the plan must fail instead.
func TestCustomizeProjectDiff_rejectsDuplicatePlannedEnvironmentKeys(t *testing.T) {
	cfg := terraform.NewResourceConfigRaw(projectRaw(nil,
		testEnvironmentRaw("dev"), testEnvironmentRaw("qa"), testEnvironmentRaw("qa")))
	_, err := resourceProject().Diff(context.Background(), &terraform.InstanceState{}, cfg, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `environment "qa" appears more than once`)
	assert.Contains(t, err.Error(), "ignore_changes = [environments]")
}

// Defense in depth: even if a plan with duplicate keys reaches apply, Update sends nothing to LaunchDarkly.
func TestResourceProjectUpdate_rejectsDuplicateEnvironmentKeysBeforeAnyWrite(t *testing.T) {
	stub, client := newStaleEnvStub(t, "staging", "qa")
	d := projectUpdateData(t,
		projectRaw(nil, testEnvironmentRaw("staging"), testEnvironmentRaw("qa")),
		projectRaw(nil, testEnvironmentRaw("dev"), testEnvironmentRaw("qa"), testEnvironmentRaw("qa")))

	diags := resourceProjectUpdate(context.Background(), d, client)
	require.True(t, diags.HasError())
	assert.Contains(t, diags[0].Summary, `environment "qa" appears more than once`)
	assert.Empty(t, stub.recordedWrites(), "no project PATCH, environment POST or DELETE")
}
