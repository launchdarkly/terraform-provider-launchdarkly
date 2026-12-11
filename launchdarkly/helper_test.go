package launchdarkly

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	ldapi "github.com/launchdarkly/api-client-go/v25"
)

func TestIsApprovalRequiredErr(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"plain approval message", errors.New(`{"code":"forbidden","message":"approval is required"}`), true},
		{"wrapped approval message", fmt.Errorf("patch failed: %w", errors.New("approval is required")), true},
		{"unrelated forbidden", errors.New(`{"code":"forbidden","message":"insufficient permissions"}`), false},
		{"unrelated error", errors.New("connection reset"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isApprovalRequiredErr(tt.err); got != tt.want {
				t.Fatalf("isApprovalRequiredErr(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

func TestAppendSegmentTargetingOps(t *testing.T) {
	rule := ldapi.UserSegmentRule{}
	target := ldapi.SegmentTarget{}

	t.Run("all empty yields no ops", func(t *testing.T) {
		ops := appendSegmentTargetingOps(nil, nil, nil, nil, nil, nil)
		if len(ops) != 0 {
			t.Fatalf("expected 0 ops for empty targeting, got %d: %+v", len(ops), ops)
		}
	})

	t.Run("only non-empty collections produce ops", func(t *testing.T) {
		ops := appendSegmentTargetingOps(nil,
			[]string{"u1"},                // included
			nil,                           // excluded (empty -> skipped)
			[]ldapi.UserSegmentRule{rule}, // rules
			nil,                           // includedContexts (empty -> skipped)
			[]ldapi.SegmentTarget{target}, // excludedContexts
		)
		gotPaths := map[string]bool{}
		for _, op := range ops {
			gotPaths[op.Path] = true
		}
		want := []string{"/included", "/rules", "/excludedContexts"}
		if len(ops) != len(want) {
			t.Fatalf("expected %d ops, got %d: %+v", len(want), len(ops), ops)
		}
		for _, p := range want {
			if !gotPaths[p] {
				t.Errorf("missing expected op path %q (got %v)", p, gotPaths)
			}
		}
		if gotPaths["/excluded"] || gotPaths["/includedContexts"] {
			t.Errorf("empty collections should not emit ops, got %v", gotPaths)
		}
	})
}

// ldapiErrFromServer returns the error the generated API client produces for
// a 400 response carrying the given message, so classification is tested
// against the real error shape (message in Body(), status line in Error()).
func ldapiErrFromServer(t *testing.T, message string) error {
	t.Helper()
	client, ts := createTestClientWithServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = fmt.Fprintf(w, `{"code":"invalid_request","message":%q}`, message)
	})
	defer ts.Close()
	_, err := client.ld.EnvironmentsApi.DeleteEnvironment(client.ctx, "proj", "env").Execute()
	if err == nil {
		t.Fatal("expected an error from the test server")
	}
	return err
}

func TestZeroEnvironmentErrorClassification(t *testing.T) {
	zeroInitial := ldapiErrFromServer(t, "You must specify at least one initial environment")
	lastInProject := ldapiErrFromServer(t, "you cannot remove the last environment from a project")
	lastInAccount := ldapiErrFromServer(t, "you cannot remove the last environment in an account")
	unrelated := ldapiErrFromServer(t, "name is required")

	t.Run("zero initial environments unsupported", func(t *testing.T) {
		if !isZeroEnvironmentProjectsUnsupportedErr(zeroInitial) {
			t.Fatal("expected the empty-environments rejection to be classified")
		}
		for name, err := range map[string]error{"nil": nil, "last in project": lastInProject, "last in account": lastInAccount, "unrelated": unrelated} {
			if isZeroEnvironmentProjectsUnsupportedErr(err) {
				t.Fatalf("%s: unexpectedly classified as the empty-environments rejection", name)
			}
		}
	})

	t.Run("last environment in project", func(t *testing.T) {
		detail := lastEnvironmentDeleteErrDetail(lastInProject, "proj", "env")
		if !strings.Contains(detail, `last environment in project "proj"`) || !strings.Contains(detail, "does not yet allow projects without environments") {
			t.Fatalf("unexpected detail: %q", detail)
		}
	})

	t.Run("last environment in account", func(t *testing.T) {
		detail := lastEnvironmentDeleteErrDetail(lastInAccount, "proj", "env")
		if !strings.Contains(detail, "last environment in this LaunchDarkly account") {
			t.Fatalf("unexpected detail: %q", detail)
		}
		if strings.Contains(detail, "does not yet allow") {
			t.Fatalf("account-level rejection must not blame instance support: %q", detail)
		}
	})

	t.Run("plain error strings", func(t *testing.T) {
		if !ldapiErrContains(errors.New("400: you cannot remove the last environment in an account"), errMsgLastEnvironmentInAccount) {
			t.Fatal("expected a plain error string to match")
		}
	})

	t.Run("other errors get no detail", func(t *testing.T) {
		for name, err := range map[string]error{"nil": nil, "zero initial": zeroInitial, "unrelated": unrelated, "plain": errors.New("connection reset")} {
			if detail := lastEnvironmentDeleteErrDetail(err, "proj", "env"); detail != "" {
				t.Fatalf("%s: expected no detail, got %q", name, detail)
			}
		}
	})
}
