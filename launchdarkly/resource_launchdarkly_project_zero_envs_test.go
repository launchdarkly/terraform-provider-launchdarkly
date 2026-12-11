package launchdarkly

// Acceptance coverage for projects without environments. Creating a project
// with an explicit empty environments list, and deleting a project's last
// environment, need a LaunchDarkly instance that allows projects without
// environments. That is not yet generally available, so these tests run only
// when LD_TF_ACC_ZERO_ENVS=1 and the token's account allows it.

import (
	"fmt"
	"os"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/acctest"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

const zeroEnvsAccEnvVar = "LD_TF_ACC_ZERO_ENVS"

func skipUnlessZeroEnvsAcc(t *testing.T) {
	t.Helper()
	if os.Getenv(zeroEnvsAccEnvVar) != "1" {
		t.Skipf("set %s=1 to run against a LaunchDarkly instance that allows projects without environments", zeroEnvsAccEnvVar)
	}
}

// testAccCheckProjectEnvironmentCount asserts how many environments the
// project has in LaunchDarkly, independent of what Terraform state says.
func testAccCheckProjectEnvironmentCount(projectKey string, want int) resource.TestCheckFunc {
	return func(_ *terraform.State) error {
		envs, _, err := getAllEnvironments(mustTestAccClient(), projectKey)
		if err != nil {
			return fmt.Errorf("failed to list environments in project %q: %s", projectKey, handleLdapiErr(err))
		}
		if got := len(envs.Items); got != want {
			keys := make([]string, 0, got)
			for _, e := range envs.Items {
				keys = append(keys, e.Key)
			}
			return fmt.Errorf("expected project %q to have %d environment(s), got %d: %v", projectKey, want, got, keys)
		}
		return nil
	}
}

func testAccProjectZeroEnvsConfig(projectKey, environments string) string {
	return fmt.Sprintf(`
resource "launchdarkly_project" "test" {
	key  = "%s"
	name = "zero environments test"
	%s
}
`, projectKey, environments)
}

const testAccZeroEnvsStandaloneEnvironment = `
resource "launchdarkly_environment" "test_env" {
	project_key = launchdarkly_project.test.key
	key         = "test-env"
	name        = "Test Environment"
	color       = "010101"
}
`

const testAccZeroEnvsNestedEnvironments = `environments = {
	  "test-env" = {
	    name  = "Test Environment"
	    color = "010101"
	  }
	}`

// TestAccProject_NoEnvironments: a project that omits environments is
// created with no environments (not LaunchDarkly's defaults), stores a null
// environments value, and plans no changes afterwards.
func TestAccProject_NoEnvironments(t *testing.T) {
	skipUnlessZeroEnvsAcc(t)
	projectKey := acctest.RandStringFromCharSet(10, acctest.CharSetAlphaNum)
	resourceName := "launchdarkly_project.test"
	config := testAccProjectZeroEnvsConfig(projectKey, "")

	resource.ParallelTest(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckProjectDestroy,
		Steps: []resource.TestStep{
			{
				Config: config,
				Check: resource.ComposeTestCheckFunc(
					testAccCheckProjectExists(resourceName),
					resource.TestCheckNoResourceAttr(resourceName, "environments.%"),
					testAccCheckProjectEnvironmentCount(projectKey, 0),
				),
			},
			{
				Config: config,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
		},
	})
}

// TestAccProject_EmptyEnvironmentsMap: `environments = {}` is authoritative.
// The project is created with none, an environment added to the map is
// created, and emptying the map again deletes the project's last
// environment.
func TestAccProject_EmptyEnvironmentsMap(t *testing.T) {
	skipUnlessZeroEnvsAcc(t)
	projectKey := acctest.RandStringFromCharSet(10, acctest.CharSetAlphaNum)
	resourceName := "launchdarkly_project.test"
	empty := testAccProjectZeroEnvsConfig(projectKey, "environments = {}")

	resource.ParallelTest(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckProjectDestroy,
		Steps: []resource.TestStep{
			{
				Config: empty,
				Check: resource.ComposeTestCheckFunc(
					testAccCheckProjectExists(resourceName),
					resource.TestCheckResourceAttr(resourceName, "environments.%", "0"),
					testAccCheckProjectEnvironmentCount(projectKey, 0),
				),
			},
			{
				Config: testAccProjectZeroEnvsConfig(projectKey, testAccZeroEnvsNestedEnvironments),
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr(resourceName, "environments.%", "1"),
					resource.TestCheckResourceAttr(resourceName, "environments.test-env.name", "Test Environment"),
					testAccCheckProjectEnvironmentCount(projectKey, 1),
				),
			},
			{
				Config: empty,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr(resourceName, "environments.%", "0"),
					testAccCheckProjectEnvironmentCount(projectKey, 0),
				),
			},
			{
				Config: empty,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
		},
	})
}

// TestAccProject_NestedToStandaloneMigration: the documented migration from
// nested environments to launchdarkly_environment resources. Removing the
// environments attribute only changes state, and an import block adopts the
// existing environment, so its SDK key survives and nothing is recreated.
func TestAccProject_NestedToStandaloneMigration(t *testing.T) {
	skipUnlessZeroEnvsAcc(t)
	projectKey := acctest.RandStringFromCharSet(10, acctest.CharSetAlphaNum)
	projectResource := "launchdarkly_project.test"
	envResource := "launchdarkly_environment.test_env"
	var sdkKey string

	migrated := testAccProjectZeroEnvsConfig(projectKey, "") + testAccZeroEnvsStandaloneEnvironment + fmt.Sprintf(`
import {
	to = launchdarkly_environment.test_env
	id = "%s/test-env"
}
`, projectKey)

	resource.ParallelTest(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckProjectDestroy,
		Steps: []resource.TestStep{
			{
				Config: testAccProjectZeroEnvsConfig(projectKey, testAccZeroEnvsNestedEnvironments),
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr(projectResource, "environments.%", "1"),
					testAccCheckProjectEnvironmentCount(projectKey, 1),
					func(s *terraform.State) error {
						sdkKey = s.RootModule().Resources[projectResource].Primary.Attributes["environments.test-env.api_key"]
						if sdkKey == "" {
							return fmt.Errorf("expected an SDK key for environment test-env")
						}
						return nil
					},
				),
			},
			{
				Config: migrated,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(projectResource, plancheck.ResourceActionUpdate),
					},
				},
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckNoResourceAttr(projectResource, "environments.%"),
					testAccCheckEnvironmentExists(envResource),
					testAccCheckProjectEnvironmentCount(projectKey, 1),
					func(s *terraform.State) error {
						got := s.RootModule().Resources[envResource].Primary.Attributes[API_KEY]
						if got != sdkKey {
							return fmt.Errorf("expected the imported environment to keep its SDK key; it changed, so the environment was recreated")
						}
						return nil
					},
				),
			},
			{
				Config: migrated,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
		},
	})
}

// TestAccEnvironment_DeleteLastInProject: a launchdarkly_environment that is
// the last environment in a project without managed environments can be
// destroyed, leaving the project with none.
func TestAccEnvironment_DeleteLastInProject(t *testing.T) {
	skipUnlessZeroEnvsAcc(t)
	projectKey := acctest.RandStringFromCharSet(10, acctest.CharSetAlphaNum)
	projectOnly := testAccProjectZeroEnvsConfig(projectKey, "")

	resource.ParallelTest(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckProjectDestroy,
		Steps: []resource.TestStep{
			{
				Config: projectOnly + testAccZeroEnvsStandaloneEnvironment,
				Check: resource.ComposeTestCheckFunc(
					testAccCheckEnvironmentExists("launchdarkly_environment.test_env"),
					testAccCheckProjectEnvironmentCount(projectKey, 1),
				),
			},
			{
				Config: projectOnly,
				Check: resource.ComposeTestCheckFunc(
					testAccCheckProjectExists("launchdarkly_project.test"),
					testAccCheckProjectEnvironmentCount(projectKey, 0),
				),
			},
		},
	})
}
