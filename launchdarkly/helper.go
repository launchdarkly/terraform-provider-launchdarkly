package launchdarkly

import (
	"fmt"
	"math/rand"
	"net"
	"net/http"
	"strings"
	"time"

	ldapi "github.com/launchdarkly/api-client-go/v25"
)

// getRandomSleepDuration returns a duration between [0, maxDuration)
func getRandomSleepDuration(maxDuration time.Duration) time.Duration {
	n := rand.Int63n(int64(maxDuration))
	return time.Duration(n)
}

func intPtr(i int) *int {
	return &i
}

func strPtr(v string) *string { return &v }

func patchReplace(path string, value interface{}) ldapi.PatchOperation {
	return ldapi.PatchOperation{
		Op:    "replace",
		Path:  path,
		Value: &value,
	}
}

func patchAdd(path string, value interface{}) ldapi.PatchOperation {
	return ldapi.PatchOperation{
		Op:    "add",
		Path:  path,
		Value: &value,
	}
}

func patchRemove(path string) ldapi.PatchOperation {
	return ldapi.PatchOperation{
		Op:   "remove",
		Path: path,
	}
}

// handleLdapiErr extracts the error message and body from a ldapi.GenericSwaggerError or simply returns the
// error  if it is not a ldapi.GenericSwaggerError
func handleLdapiErr(err error) error {
	if err == nil {
		return nil
	}
	if swaggerErr, ok := err.(*ldapi.GenericOpenAPIError); ok {
		return fmt.Errorf("%s: %s", swaggerErr.Error(), string(swaggerErr.Body()))
	}
	return err
}

func isTimeoutError(err error) bool {
	e, ok := err.(net.Error)
	return ok && e.Timeout()
}

// isApprovalRequiredErr reports whether err is a LaunchDarkly API rejection
// caused by an approval requirement. When approvals are enabled for a
// resource, the API rejects direct mutations with HTTP 403 and the body
// {"code":"forbidden","message":"approval is required"}. Segment approvals
// gate targeting changes (included / excluded / rules / *_contexts). A token
// whose role includes the "bypassRequiredSegmentApproval" action is not
// subject to the gate, so this error surfaces only for tokens lacking that
// permission. See issue #370. Keyed on the message rather than the bare 403
// so ordinary permission-denied 403s are not misclassified.
func isApprovalRequiredErr(err error) bool {
	return ldapiErrContains(err, "approval is required")
}

// Error messages LaunchDarkly returns (HTTP 400) when a project would be left
// with no environments. Servers that do not yet allow projects without
// environments reject both an explicitly empty environments list on project
// creation and deleting a project's last environment. Every server rejects
// deleting the last environment in the whole account.
const (
	errMsgZeroInitialEnvironments     = "at least one initial environment"
	errMsgLastEnvironmentInProject    = "you cannot remove the last environment from a project"
	errMsgLastEnvironmentInAccount    = "you cannot remove the last environment in an account"
	zeroEnvironmentProjectsSupportTip = "This LaunchDarkly instance does not yet allow projects without environments."
)

// ldapiErrContains reports whether err carries marker in either the API
// response body or the error string. The API client returns the response
// payload via Body(); err.Error() only carries the HTTP status line.
func ldapiErrContains(err error, marker string) bool {
	if err == nil {
		return false
	}
	if swaggerErr, ok := err.(*ldapi.GenericOpenAPIError); ok {
		if strings.Contains(string(swaggerErr.Body()), marker) {
			return true
		}
	}
	return strings.Contains(err.Error(), marker)
}

// isZeroEnvironmentProjectsUnsupportedErr reports whether err is the
// rejection of a project create request with an empty environments list,
// returned by LaunchDarkly instances that do not allow projects without
// environments.
func isZeroEnvironmentProjectsUnsupportedErr(err error) bool {
	return ldapiErrContains(err, errMsgZeroInitialEnvironments)
}

// lastEnvironmentDeleteErrDetail returns an actionable explanation when err
// is LaunchDarkly's rejection of deleting a project's or the account's last
// environment, and "" for any other error.
func lastEnvironmentDeleteErrDetail(err error, projectKey, envKey string) string {
	switch {
	case ldapiErrContains(err, errMsgLastEnvironmentInAccount):
		return fmt.Sprintf("Environment %q is the last environment in this LaunchDarkly account, and LaunchDarkly does not allow deleting it. "+
			"Create another environment, in project %q or any other project, before deleting this one, or keep it.", envKey, projectKey)
	case ldapiErrContains(err, errMsgLastEnvironmentInProject):
		return fmt.Sprintf("Environment %q is the last environment in project %q. %s "+
			"Create another environment in the project before deleting this one, or delete the project instead.", envKey, projectKey, zeroEnvironmentProjectsSupportTip)
	default:
		return ""
	}
}

func isStatusNotFound(response *http.Response) bool {
	if response != nil && response.StatusCode == http.StatusNotFound {
		return true
	}
	return false
}

func isStatusConflict(response *http.Response) bool {
	if response != nil && response.StatusCode == http.StatusConflict {
		return true
	}
	return false
}

func interfaceSliceToStringSlice(input []interface{}) []string {
	o := make([]string, 0, len(input))
	for _, v := range input {
		o = append(o, v.(string))
	}
	return o
}

func stringInSlice(a string, list []string) bool {
	for _, b := range list {
		if b == a {
			return true
		}
	}
	return false
}

func addForceNewDescription(description string, forceNew bool) string {
	if forceNew {
		description += " A change in this field forces the destruction of the existing resource and the creation of a new one."
	}
	return description
}

func oxfordCommaJoin(str []string) string {
	output := ""
	for idx, key := range str {
		output += fmt.Sprintf("`%s`", key)
		if idx < len(str)-2 {
			output += ", "
		} else if idx == len(str)-2 {
			output += ", and "
		}
	}
	return output
}

func splitID(id string, expectedParts int) []string {
	parts := strings.Split(id, "/")
	if len(parts) != expectedParts {
		return nil
	}
	return parts
}
