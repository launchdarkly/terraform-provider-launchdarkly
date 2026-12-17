package launchdarkly

import (
	"fmt"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/acctest"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// Project resources should be formatted with a random project key because acceptance tests
// are run in parallel on a single account.
//
// As of REL-14236 environments is an authoritative map keyed by env key
// (`environments = { "key" = { ... } }`): the count key is `environments.%`
// and elements are addressed `environments.<key>.<attr>`. The object also has
// an Optional+Computed `key` attribute that equals the map key (configs may
// omit it). A project must declare at least one environment.
const (
	testAccProjectCreate = `
resource "launchdarkly_project" "test" {
	key = "%s"
	name = "test project"
	tags = [ "terraform", "test" ]
	environments = {
	  "test-env" = {
	    name  = "Test Environment"
	    color = "010101"
	  }
	}
}
`
	testAccProjectUpdate = `
resource "launchdarkly_project" "test" {
	key = "%s"
	name = "awesome test project"
	tags = [ "terraform" ]
	environments = {
	  "test-env" = {
	    name  = "Test Environment 2.0"
	    color = "020202"
	  }
	}
}
`

	testAccProjectUpdateRemoveOptional = `
resource "launchdarkly_project" "test" {
	key = "%s"
	name = "awesome test project"
	environments = {
	  "test-env" = {
	    name  = "Test Environment 2.0"
	    color = "020202"
	  }
	}
}
`

	testAccProjectWithEnvironment = `
resource "launchdarkly_project" "env_test" {
	key = "%s"
	name = "test project"
	environments = {
	  "test-env" = {
	    name = "test environment"
	    color = "000000"
	    tags = ["terraform", "test"]
	  }
	}
}
`

	testAccProjectWithEnvironmentUpdate = `
resource "launchdarkly_project" "env_test" {
	key = "%s"
	name = "test project"
	environments = {
	  "test-env" = {
	    name = "test environment updated"
	    color = "AAAAAA"
	    tags = ["terraform", "test", "updated"]
	    default_ttl = 30
	    secure_mode = true
	    default_track_events = true
	    require_comments = true
	    confirm_changes = true
	  }
	  "new-approvals-env" = {
	    name = "New approvals environment"
	    color = "EEEEEE"
	    tags = ["new"]
	    approval_settings = {
	      required                   = true
	      can_review_own_request     = true
	      min_num_approvals          = 2
	    }
	  }
	}
}
`

	testAccProjectWithEnvironmentUpdateApprovalSettings = `
resource "launchdarkly_project" "env_test" {
	key = "%s"
	name = "test project"
	environments = {
	  "test-env" = {
	    name = "test environment updated"
	    color = "AAAAAA"
	    tags = ["terraform", "test", "updated"]
	    default_ttl = 30
	    secure_mode = true
	    default_track_events = true
	    require_comments = true
	    confirm_changes = true
	  }
	  "new-approvals-env" = {
	    name = "New approvals environment"
	    color = "EEEEEE"
	    tags = ["new"]
	    approval_settings = {
	      required_approval_tags     = ["approvals_required"]
	      can_review_own_request     = false
	      min_num_approvals          = 1
	      can_apply_declined_changes = false
	    }
	  }
	}
}
`

	testAccProjectWithEnvironmentUpdateRemove = `
resource "launchdarkly_project" "env_test" {
	key = "%s"
	name = "test project"
	environments = {
	  "test-env" = {
	    name = "test environment updated"
	    color = "AAAAAA"
	  }
	}
}
`

	testAccProjectClientSideAvailabilityTrue = `
resource "launchdarkly_project" "test" {
	key = "%s"
	name = "test project"
	default_client_side_availability = {
		using_environment_id = true
		using_mobile_key = true
	}
	tags = [ "terraform", "test" ]
	environments = {
	  "test-env" = {
	    name  = "Test Environment"
	    color = "010101"
	  }
	}
}
`

	testAccProjectWithManyEnvironments = `
locals {
  envs = [for n in range(25) : format("%s", n)]
}


resource "launchdarkly_project" "many_envs" {
  key  = "%s"
  name = "Project with many environments"

  environments = {
    for n in local.envs : format("env-%s", n) => {
      name  = format("Env %s", n)
      color = "000000"
    }
  }

	tags = [ "terraform", "test" ]
}
`
	testAccProjectWithEnvApprovalSettings = `
resource "launchdarkly_project" "approval_env_test" {
	key = "%s"
	name = "test project"
	environments = {
	  "approval-env" = {
	    name = "env with approval settings"
	    color = "AAAAAA"
	    approval_settings = {
	      can_review_own_request     = false
	      can_apply_declined_changes = false
	      min_num_approvals          = 2
	      required                   = true
	    }
	  }
	  "default-env" = {
	    name = "env with default approval settings"
	    color = "AAAAAA"
	  }
	}
}`

	testAccProjectWithEnvApprovalSettingsUpdate = `
resource "launchdarkly_project" "approval_env_test" {
	key = "%s"
	name = "test project"
	environments = {
	  "new-env" = {
	    name = "New env with approval settings"
	    color = "AAAAAA"
	    approval_settings = {
	      can_review_own_request     = false
	      can_apply_declined_changes = false
	      min_num_approvals          = 1
	      required                   = false
	    }
	  }
	  "approval-env" = {
	    name = "env with approval settings"
	    color = "AAAAAA"
	    approval_settings = {
	      can_review_own_request     = false
	      can_apply_declined_changes = false
	      min_num_approvals          = 2
	      required                   = true
	    }
	  }
	  "default-env" = {
	    name = "env with default approval settings"
	    color = "AAAAAA"
	  }
	}
}`

	testAccProjectRenameEnvA = `
resource "launchdarkly_project" "rename" {
	key  = "%s"
	name = "rename project"
	environments = {
	  "alpha" = {
	    key   = "alpha"
	    name  = "Alpha"
	    color = "010101"
	  }
	}
}
`

	testAccProjectRenameEnvB = `
resource "launchdarkly_project" "rename" {
	key  = "%s"
	name = "rename project"
	environments = {
	  "beta" = {
	    key   = "beta"
	    name  = "Beta"
	    color = "020202"
	  }
	}
}
`
)

func TestAccProject_Create(t *testing.T) {
	projectKey := acctest.RandStringFromCharSet(10, acctest.CharSetAlphaNum)
	resourceName := "launchdarkly_project.test"
	resource.ParallelTest(t, resource.TestCase{
		PreCheck: func() {
			testAccPreCheck(t)
		},
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckProjectDestroy,
		Steps: []resource.TestStep{
			{
				Config: fmt.Sprintf(testAccProjectCreate, projectKey),
				Check: resource.ComposeTestCheckFunc(
					testAccCheckProjectExists(resourceName),
					resource.TestCheckResourceAttr(resourceName, KEY, projectKey),
					resource.TestCheckResourceAttr(resourceName, NAME, "test project"),
					resource.TestCheckResourceAttr(resourceName, "tags.#", "2"),
					resource.TestCheckResourceAttr(resourceName, "tags.0", "terraform"),
					resource.TestCheckResourceAttr(resourceName, "tags.1", "test"),
				),
			},
			{
				ResourceName:      resourceName,
				ImportState:       true,
				ImportStateVerify: true,
			},
		},
	})
}

func TestAccProject_Update(t *testing.T) {
	projectKey := acctest.RandStringFromCharSet(10, acctest.CharSetAlphaNum)
	resourceName := "launchdarkly_project.test"
	resource.ParallelTest(t, resource.TestCase{
		PreCheck: func() {
			testAccPreCheck(t)
		},
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckProjectDestroy,
		Steps: []resource.TestStep{
			{
				Config: fmt.Sprintf(testAccProjectCreate, projectKey),
				Check: resource.ComposeTestCheckFunc(
					testAccCheckProjectExists(resourceName),
					resource.TestCheckResourceAttr(resourceName, KEY, projectKey),
					resource.TestCheckResourceAttr(resourceName, NAME, "test project"),
					resource.TestCheckResourceAttr(resourceName, "tags.#", "2"),
					resource.TestCheckResourceAttr(resourceName, "tags.0", "terraform"),
					resource.TestCheckResourceAttr(resourceName, "tags.1", "test"),
					resource.TestCheckResourceAttr(resourceName, "environments.%", "1"),
					resource.TestCheckResourceAttr(resourceName, "environments.test-env.name", "Test Environment"),
					resource.TestCheckResourceAttr(resourceName, "environments.test-env.color", "010101"),
					// key is Optional+Computed and defaults to the map key even
					// when omitted from config.
					resource.TestCheckResourceAttr(resourceName, "environments.test-env.key", "test-env"),
				),
			},
			{
				Config: fmt.Sprintf(testAccProjectUpdate, projectKey),
				Check: resource.ComposeTestCheckFunc(
					testAccCheckProjectExists(resourceName),
					resource.TestCheckResourceAttr(resourceName, KEY, projectKey),
					resource.TestCheckResourceAttr(resourceName, NAME, "awesome test project"),
					resource.TestCheckResourceAttr(resourceName, "tags.#", "1"),
					resource.TestCheckResourceAttr(resourceName, "tags.0", "terraform"),
					resource.TestCheckResourceAttr(resourceName, "environments.%", "1"),
					resource.TestCheckResourceAttr(resourceName, "environments.test-env.name", "Test Environment 2.0"),
					resource.TestCheckResourceAttr(resourceName, "environments.test-env.color", "020202"),
				),
			},
			{ // make sure that removal of optional attributes reverts them to their null value
				Config: fmt.Sprintf(testAccProjectUpdateRemoveOptional, projectKey),
				Check: resource.ComposeTestCheckFunc(
					testAccCheckProjectExists(resourceName),
					resource.TestCheckResourceAttr(resourceName, KEY, projectKey),
					resource.TestCheckResourceAttr(resourceName, NAME, "awesome test project"),
					resource.TestCheckNoResourceAttr(resourceName, "tags.#"),
				),
			},
			{
				ResourceName:      resourceName,
				ImportState:       true,
				ImportStateVerify: true,
			},
		},
	})
}

func TestAccProject_CSA_Update_And_Revert(t *testing.T) {
	projectKey := acctest.RandStringFromCharSet(10, acctest.CharSetAlphaNum)
	resourceName := "launchdarkly_project.test"
	resource.ParallelTest(t, resource.TestCase{
		PreCheck: func() {
			testAccPreCheck(t)
		},
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckProjectDestroy,
		Steps: []resource.TestStep{
			{
				Config: fmt.Sprintf(testAccProjectCreate, projectKey),
				Check: resource.ComposeTestCheckFunc(
					testAccCheckProjectExists(resourceName),
					resource.TestCheckResourceAttr(resourceName, KEY, projectKey),
					resource.TestCheckResourceAttr(resourceName, NAME, "test project"),
					// default_client_side_availability is Optional-only; when
					// the user omits it, state stays null and the LD-API
					// defaults are not surfaced.
					resource.TestCheckNoResourceAttr(resourceName, "default_client_side_availability.%"),
				),
			},
			{
				Config: fmt.Sprintf(testAccProjectClientSideAvailabilityTrue, projectKey),
				Check: resource.ComposeTestCheckFunc(
					testAccCheckProjectExists(resourceName),
					resource.TestCheckResourceAttr(resourceName, KEY, projectKey),
					resource.TestCheckResourceAttr(resourceName, NAME, "test project"),
					resource.TestCheckResourceAttr(resourceName, "default_client_side_availability.using_environment_id", "true"),
					resource.TestCheckResourceAttr(resourceName, "default_client_side_availability.using_mobile_key", "true"),
				),
			},
			{ // make sure that removal of optional attributes reverts them to their default value
				Config: fmt.Sprintf(testAccProjectUpdateRemoveOptional, projectKey),
				Check: resource.ComposeTestCheckFunc(
					testAccCheckProjectExists(resourceName),
					resource.TestCheckResourceAttr(resourceName, KEY, projectKey),
					resource.TestCheckResourceAttr(resourceName, NAME, "awesome test project"),
					// Removing default_client_side_availability from config
					// drops it from state.
					resource.TestCheckNoResourceAttr(resourceName, "default_client_side_availability.%"),
				),
			},
			{
				ResourceName:      resourceName,
				ImportState:       true,
				ImportStateVerify: true,
			},
		},
	})
}

func TestAccProject_WithEnvironments(t *testing.T) {
	projectKey := acctest.RandStringFromCharSet(10, acctest.CharSetAlphaNum)
	resourceName := "launchdarkly_project.env_test"
	resource.ParallelTest(t, resource.TestCase{
		PreCheck: func() {
			testAccPreCheck(t)
		},
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckProjectDestroy,
		Steps: []resource.TestStep{
			{
				Config: fmt.Sprintf(testAccProjectWithEnvironment, projectKey),
				Check: resource.ComposeTestCheckFunc(
					testAccCheckProjectExists(resourceName),
					resource.TestCheckResourceAttr(resourceName, KEY, projectKey),
					resource.TestCheckResourceAttr(resourceName, NAME, "test project"),
					resource.TestCheckResourceAttr(resourceName, "environments.%", "1"),
					resource.TestCheckResourceAttr(resourceName, "environments.test-env.name", "test environment"),
					resource.TestCheckResourceAttr(resourceName, "environments.test-env.tags.#", "2"),
					resource.TestCheckResourceAttr(resourceName, "environments.test-env.color", "000000"),

					// default environment values
					resource.TestCheckResourceAttr(resourceName, "environments.test-env.default_ttl", "0"),
					resource.TestCheckResourceAttr(resourceName, "environments.test-env.secure_mode", "false"),
					resource.TestCheckResourceAttr(resourceName, "environments.test-env.default_track_events", "false"),
					resource.TestCheckResourceAttr(resourceName, "environments.test-env.require_comments", "false"),
					resource.TestCheckResourceAttr(resourceName, "environments.test-env.confirm_changes", "false"),
				),
			},
			{
				ResourceName:      resourceName,
				ImportState:       true,
				ImportStateVerify: true,
			},
			{
				Config: fmt.Sprintf(testAccProjectWithEnvironmentUpdate, projectKey),
				Check: resource.ComposeTestCheckFunc(
					testAccCheckProjectExists(resourceName),
					resource.TestCheckResourceAttr(resourceName, KEY, projectKey),
					resource.TestCheckResourceAttr(resourceName, NAME, "test project"),
					resource.TestCheckResourceAttr(resourceName, "environments.%", "2"),

					// Check test-env was updated
					resource.TestCheckResourceAttr(resourceName, "environments.test-env.name", "test environment updated"),
					resource.TestCheckResourceAttr(resourceName, "environments.test-env.tags.#", "3"),
					resource.TestCheckResourceAttr(resourceName, "environments.test-env.color", "AAAAAA"),
					resource.TestCheckResourceAttr(resourceName, "environments.test-env.default_ttl", "30"),
					resource.TestCheckResourceAttr(resourceName, "environments.test-env.secure_mode", "true"),
					resource.TestCheckResourceAttr(resourceName, "environments.test-env.default_track_events", "true"),
					resource.TestCheckResourceAttr(resourceName, "environments.test-env.require_comments", "true"),
					resource.TestCheckResourceAttr(resourceName, "environments.test-env.confirm_changes", "true"),

					// Check new-approvals-env is created
					resource.TestCheckResourceAttr(resourceName, "environments.new-approvals-env.name", "New approvals environment"),
					resource.TestCheckResourceAttr(resourceName, "environments.new-approvals-env.tags.#", "1"),
					resource.TestCheckResourceAttr(resourceName, "environments.new-approvals-env.color", "EEEEEE"),
					resource.TestCheckResourceAttr(resourceName, "environments.new-approvals-env.default_ttl", "0"),
					resource.TestCheckResourceAttr(resourceName, "environments.new-approvals-env.secure_mode", "false"),
					resource.TestCheckResourceAttr(resourceName, "environments.new-approvals-env.default_track_events", "false"),
					resource.TestCheckResourceAttr(resourceName, "environments.new-approvals-env.require_comments", "false"),
					resource.TestCheckResourceAttr(resourceName, "environments.new-approvals-env.confirm_changes", "false"),
					resource.TestCheckResourceAttr(resourceName, "environments.new-approvals-env.approval_settings.required", "true"),
					resource.TestCheckResourceAttr(resourceName, "environments.new-approvals-env.approval_settings.can_review_own_request", "true"),
					resource.TestCheckResourceAttr(resourceName, "environments.new-approvals-env.approval_settings.min_num_approvals", "2"),
					resource.TestCheckResourceAttr(resourceName, "environments.new-approvals-env.approval_settings.can_apply_declined_changes", "true"), // defaults to true
				),
			},
			{
				ResourceName: resourceName,
				ImportState:  true,
			},
			{
				Config: fmt.Sprintf(testAccProjectWithEnvironmentUpdateApprovalSettings, projectKey),
				Check: resource.ComposeTestCheckFunc(
					testAccCheckProjectExists(resourceName),
					resource.TestCheckResourceAttr(resourceName, KEY, projectKey),
					resource.TestCheckResourceAttr(resourceName, NAME, "test project"),
					resource.TestCheckResourceAttr(resourceName, "environments.%", "2"),

					// Check approval_settings have updated as expected
					resource.TestCheckResourceAttr(resourceName, "environments.new-approvals-env.name", "New approvals environment"),
					resource.TestCheckResourceAttr(resourceName, "environments.new-approvals-env.tags.#", "1"),
					resource.TestCheckResourceAttr(resourceName, "environments.new-approvals-env.color", "EEEEEE"),
					resource.TestCheckResourceAttr(resourceName, "environments.new-approvals-env.default_ttl", "0"),
					resource.TestCheckResourceAttr(resourceName, "environments.new-approvals-env.secure_mode", "false"),
					resource.TestCheckResourceAttr(resourceName, "environments.new-approvals-env.default_track_events", "false"),
					resource.TestCheckResourceAttr(resourceName, "environments.new-approvals-env.require_comments", "false"),
					resource.TestCheckResourceAttr(resourceName, "environments.new-approvals-env.confirm_changes", "false"),
					resource.TestCheckResourceAttr(resourceName, "environments.new-approvals-env.approval_settings.required", "false"),
					resource.TestCheckResourceAttr(resourceName, "environments.new-approvals-env.approval_settings.required_approval_tags.0", "approvals_required"),
					resource.TestCheckResourceAttr(resourceName, "environments.new-approvals-env.approval_settings.can_review_own_request", "false"),
					resource.TestCheckResourceAttr(resourceName, "environments.new-approvals-env.approval_settings.min_num_approvals", "1"),
					resource.TestCheckResourceAttr(resourceName, "environments.new-approvals-env.approval_settings.can_apply_declined_changes", "false"),
				),
			},
			{
				ResourceName: resourceName,
				ImportState:  true,
			},
			{
				Config: fmt.Sprintf(testAccProjectWithEnvironmentUpdateRemove, projectKey),
				Check: resource.ComposeTestCheckFunc(
					testAccCheckProjectExists(resourceName),
					resource.TestCheckResourceAttr(resourceName, KEY, projectKey),
					resource.TestCheckResourceAttr(resourceName, NAME, "test project"),
					resource.TestCheckResourceAttr(resourceName, "environments.%", "1"),

					// Check that optional attributes defaulted back to false
					resource.TestCheckResourceAttr(resourceName, "environments.test-env.name", "test environment updated"),
					resource.TestCheckResourceAttr(resourceName, "environments.test-env.tags.#", "0"),
					resource.TestCheckResourceAttr(resourceName, "environments.test-env.color", "AAAAAA"),
					resource.TestCheckResourceAttr(resourceName, "environments.test-env.default_ttl", "0"),
					resource.TestCheckResourceAttr(resourceName, "environments.test-env.secure_mode", "false"),
					resource.TestCheckResourceAttr(resourceName, "environments.test-env.default_track_events", "false"),
					resource.TestCheckResourceAttr(resourceName, "environments.test-env.require_comments", "false"),
					resource.TestCheckResourceAttr(resourceName, "environments.test-env.confirm_changes", "false"),
				),
			},
			{
				ResourceName:      resourceName,
				ImportState:       true,
				ImportStateVerify: true,
			},
		},
	})
}

func TestAccProject_EnvApprovalUpdate(t *testing.T) {
	projectKey := acctest.RandStringFromCharSet(10, acctest.CharSetAlphaNum)
	resourceName := "launchdarkly_project.approval_env_test"
	resource.ParallelTest(t, resource.TestCase{
		PreCheck: func() {
			testAccPreCheck(t)
		},
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckProjectDestroy,
		Steps: []resource.TestStep{
			{
				Config: fmt.Sprintf(testAccProjectWithEnvApprovalSettings, projectKey),
				Check: resource.ComposeTestCheckFunc(
					testAccCheckProjectExists(resourceName),
					resource.TestCheckResourceAttr(resourceName, KEY, projectKey),
					resource.TestCheckResourceAttr(resourceName, NAME, "test project"),
					resource.TestCheckResourceAttr(resourceName, "environments.%", "2"),
					resource.TestCheckResourceAttr(resourceName, "environments.approval-env.name", "env with approval settings"),
					resource.TestCheckResourceAttr(resourceName, "environments.approval-env.approval_settings.required", "true"),
					resource.TestCheckResourceAttr(resourceName, "environments.approval-env.approval_settings.min_num_approvals", "2"),
					resource.TestCheckResourceAttr(resourceName, "environments.default-env.name", "env with default approval settings"),
					// default-env omits approval_settings so state stays null.
					resource.TestCheckNoResourceAttr(resourceName, "environments.default-env.approval_settings.%"),
				),
			},
			{
				ResourceName:      resourceName,
				ImportState:       true,
				ImportStateVerify: true,
			},
			{
				Config: fmt.Sprintf(testAccProjectWithEnvApprovalSettingsUpdate, projectKey),
				Check: resource.ComposeTestCheckFunc(
					testAccCheckProjectExists(resourceName),
					resource.TestCheckResourceAttr(resourceName, KEY, projectKey),
					resource.TestCheckResourceAttr(resourceName, NAME, "test project"),
					resource.TestCheckResourceAttr(resourceName, "environments.%", "3"),
					resource.TestCheckResourceAttr(resourceName, "environments.new-env.name", "New env with approval settings"),
					resource.TestCheckResourceAttr(resourceName, "environments.new-env.approval_settings.required", "false"),
					resource.TestCheckResourceAttr(resourceName, "environments.new-env.approval_settings.min_num_approvals", "1"),
					resource.TestCheckResourceAttr(resourceName, "environments.approval-env.name", "env with approval settings"),
					resource.TestCheckResourceAttr(resourceName, "environments.approval-env.approval_settings.required", "true"),
					resource.TestCheckResourceAttr(resourceName, "environments.approval-env.approval_settings.min_num_approvals", "2"),
					resource.TestCheckResourceAttr(resourceName, "environments.default-env.name", "env with default approval settings"),
					// default-env omits approval_settings so state stays null.
					resource.TestCheckNoResourceAttr(resourceName, "environments.default-env.approval_settings.%"),
				),
			},
			{
				ResourceName:      resourceName,
				ImportState:       true,
				ImportStateVerify: true,
				// new-env in Step 3 declares an approval_settings whose values
				// collapse to the LD defaults. On Import we have no prior state
				// to tell "user declared" from "user omitted", so we fall back
				// to an isZero heuristic that collapses the all-defaults case to
				// null. Ignore that drift here.
				ImportStateVerifyIgnore: []string{"environments.new-env.approval_settings.%", "environments.new-env.approval_settings.%", "environments.new-env.approval_settings.required", "environments.new-env.approval_settings.min_num_approvals", "environments.new-env.approval_settings.can_review_own_request", "environments.new-env.approval_settings.can_apply_declined_changes", "environments.new-env.approval_settings.auto_apply_approved_changes", "environments.new-env.approval_settings.service_kind", "environments.new-env.approval_settings.service_config.%", "environments.new-env.approval_settings.required_approval_tags.#"},
			},
		},
	})
}

func TestAccProject_ManyEnvironments(t *testing.T) {
	projectKey := acctest.RandStringFromCharSet(10, acctest.CharSetAlphaNum)
	resourceName := "launchdarkly_project.many_envs"
	resource.ParallelTest(t, resource.TestCase{
		PreCheck: func() {
			testAccPreCheck(t)
		},
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckProjectDestroy,
		Steps: []resource.TestStep{
			{
				Config: fmt.Sprintf(testAccProjectWithManyEnvironments, "%d", projectKey, "%s", "%s"),
				Check: resource.ComposeTestCheckFunc(
					testAccCheckProjectExists(resourceName),
					resource.TestCheckResourceAttr(resourceName, KEY, projectKey),
					resource.TestCheckResourceAttr(resourceName, NAME, "Project with many environments"),
					resource.TestCheckResourceAttr(resourceName, "environments.%", "25"),
					resource.TestCheckResourceAttr(resourceName, "tags.#", "2"),
					resource.TestCheckResourceAttr(resourceName, "tags.0", "terraform"),
					resource.TestCheckResourceAttr(resourceName, "tags.1", "test"),
				),
			},
			{
				// environments is now a map keyed by env key, so import is
				// order-independent and ImportStateVerify is no longer flaky on
				// the 25-environment project.
				ResourceName:      resourceName,
				ImportState:       true,
				ImportStateVerify: true,
			},
		},
	})
}

// TestAccProject_RenameEnvironment renames an environment by changing its map
// key. Because the LaunchDarkly API rejects deleting a project's last
// environment, the provider must create the new env before deleting the old
// one (1 -> 2 -> 1). The old env is deleted (authoritative management) and the
// new env exists afterwards.
func TestAccProject_RenameEnvironment(t *testing.T) {
	projectKey := acctest.RandStringFromCharSet(10, acctest.CharSetAlphaNum)
	resourceName := "launchdarkly_project.rename"
	resource.ParallelTest(t, resource.TestCase{
		PreCheck: func() {
			testAccPreCheck(t)
		},
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckProjectDestroy,
		Steps: []resource.TestStep{
			{
				Config: fmt.Sprintf(testAccProjectRenameEnvA, projectKey),
				Check: resource.ComposeTestCheckFunc(
					testAccCheckProjectExists(resourceName),
					resource.TestCheckResourceAttr(resourceName, "environments.%", "1"),
					resource.TestCheckResourceAttr(resourceName, "environments.alpha.key", "alpha"),
					testAccCheckEnvironmentExistsInProject(projectKey, "alpha"),
				),
			},
			{
				// Rename alpha -> beta. New env is created before the old one is
				// deleted, so the project is never left with zero environments.
				Config: fmt.Sprintf(testAccProjectRenameEnvB, projectKey),
				Check: resource.ComposeTestCheckFunc(
					testAccCheckProjectExists(resourceName),
					resource.TestCheckResourceAttr(resourceName, "environments.%", "1"),
					resource.TestCheckResourceAttr(resourceName, "environments.beta.key", "beta"),
					resource.TestCheckNoResourceAttr(resourceName, "environments.alpha.key"),
					testAccCheckEnvironmentExistsInProject(projectKey, "beta"),
				),
			},
		},
	})
}

func TestAccProject_ViewAssociationRequirement(t *testing.T) {
	projectKey := acctest.RandStringFromCharSet(10, acctest.CharSetAlphaNum)
	resourceName := "launchdarkly_project.view_req_test"

	// Test config with view association requirements disabled (default)
	testAccProjectViewReqDefault := fmt.Sprintf(`
resource "launchdarkly_project" "view_req_test" {
	key  = "%s"
	name = "View Requirement Test"
	environments = {
	  "test-env" = {
	    name  = "Test Environment"
	    color = "010101"
	  }
	}
}
`, projectKey)

	// Test config with view association requirements enabled
	testAccProjectViewReqEnabled := fmt.Sprintf(`
resource "launchdarkly_project" "view_req_test" {
	key  = "%s"
	name = "View Requirement Test"
	require_view_association_for_new_flags    = true
	require_view_association_for_new_segments = true
	environments = {
	  "test-env" = {
	    name  = "Test Environment"
	    color = "010101"
	  }
	}
}
`, projectKey)

	// Test config with only flags view association requirement enabled
	testAccProjectViewReqFlagsOnly := fmt.Sprintf(`
resource "launchdarkly_project" "view_req_test" {
	key  = "%s"
	name = "View Requirement Test"
	require_view_association_for_new_flags    = true
	require_view_association_for_new_segments = false
	environments = {
	  "test-env" = {
	    name  = "Test Environment"
	    color = "010101"
	  }
	}
}
`, projectKey)

	resource.ParallelTest(t, resource.TestCase{
		PreCheck: func() {
			testAccPreCheck(t)
		},
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckProjectDestroy,
		Steps: []resource.TestStep{
			{
				// Create with defaults (both false)
				Config: testAccProjectViewReqDefault,
				Check: resource.ComposeTestCheckFunc(
					testAccCheckProjectExists(resourceName),
					resource.TestCheckResourceAttr(resourceName, KEY, projectKey),
					resource.TestCheckResourceAttr(resourceName, REQUIRE_VIEW_ASSOCIATION_FOR_NEW_FLAGS, "false"),
					resource.TestCheckResourceAttr(resourceName, REQUIRE_VIEW_ASSOCIATION_FOR_NEW_SEGMENTS, "false"),
				),
			},
			{
				// Update to enable both
				Config: testAccProjectViewReqEnabled,
				Check: resource.ComposeTestCheckFunc(
					testAccCheckProjectExists(resourceName),
					resource.TestCheckResourceAttr(resourceName, KEY, projectKey),
					resource.TestCheckResourceAttr(resourceName, REQUIRE_VIEW_ASSOCIATION_FOR_NEW_FLAGS, "true"),
					resource.TestCheckResourceAttr(resourceName, REQUIRE_VIEW_ASSOCIATION_FOR_NEW_SEGMENTS, "true"),
				),
			},
			{
				// Update to enable only flags
				Config: testAccProjectViewReqFlagsOnly,
				Check: resource.ComposeTestCheckFunc(
					testAccCheckProjectExists(resourceName),
					resource.TestCheckResourceAttr(resourceName, KEY, projectKey),
					resource.TestCheckResourceAttr(resourceName, REQUIRE_VIEW_ASSOCIATION_FOR_NEW_FLAGS, "true"),
					resource.TestCheckResourceAttr(resourceName, REQUIRE_VIEW_ASSOCIATION_FOR_NEW_SEGMENTS, "false"),
				),
			},
			{
				// Import test
				ResourceName:      resourceName,
				ImportState:       true,
				ImportStateVerify: true,
			},
		},
	})
}

func testAccCheckProjectExists(resourceName string) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		rs, ok := s.RootModule().Resources[resourceName]
		if !ok {
			return fmt.Errorf("not found: %s", resourceName)
		}
		if rs.Primary.ID == "" {
			return fmt.Errorf("project ID is not set")
		}

		client := mustTestAccClient()
		_, _, err := client.ld.ProjectsApi.GetProject(client.ctx, rs.Primary.ID).Execute()
		if err != nil {
			return fmt.Errorf("received an error getting project. %s", err)
		}
		return nil
	}
}

// testAccCheckEnvironmentExistsInProject asserts an environment is still
// present on the project — used to prove an unmanaged environment was not
// deleted by an apply.
func testAccCheckEnvironmentExistsInProject(projectKey, envKey string) resource.TestCheckFunc {
	return func(_ *terraform.State) error {
		client := mustTestAccClient()
		_, _, err := client.ld.EnvironmentsApi.GetEnvironment(client.ctx, projectKey, envKey).Execute()
		if err != nil {
			return fmt.Errorf("expected out-of-band environment %q to still exist in project %q: %s", envKey, projectKey, err)
		}
		return nil
	}
}

// testAccCheckProjectDestroy verifies the project has been destroyed
func testAccCheckProjectDestroy(s *terraform.State) error {
	client := mustTestAccClient()
	for _, rs := range s.RootModule().Resources {
		if rs.Type != "launchdarkly_project" {
			continue
		}

		_, res, err := client.ld.ProjectsApi.GetProject(client.ctx, rs.Primary.ID).Execute()

		if isStatusNotFound(res) {
			continue
		}

		if err != nil {
			return err
		}

		return fmt.Errorf("project %s still exists", rs.Primary.ID)
	}
	return nil
}

// TestAccProject_ViewAssociationRequirement_CreateEnabled covers the create-time
// branch of viewAssociationSettingNeedsPatch: a project created with the view
// association requirements set to true from the start must patch them during
// Create (#545 made create skip the default-false patch; true must still land).
func TestAccProject_ViewAssociationRequirement_CreateEnabled(t *testing.T) {
	projectKey := acctest.RandStringFromCharSet(10, acctest.CharSetAlphaNum)
	resourceName := "launchdarkly_project.view_req_create"

	testAccProjectViewReqCreateEnabled := fmt.Sprintf(`
resource "launchdarkly_project" "view_req_create" {
	key  = "%s"
	name = "View Requirement Create Test"
	require_view_association_for_new_flags    = true
	require_view_association_for_new_segments = true
	environments = {
	  "test-env" = {
	    name  = "Test Environment"
	    color = "010101"
	  }
	}
}
`, projectKey)

	testAccProjectViewReqCreateDisabled := fmt.Sprintf(`
resource "launchdarkly_project" "view_req_create" {
	key  = "%s"
	name = "View Requirement Create Test"
	environments = {
	  "test-env" = {
	    name  = "Test Environment"
	    color = "010101"
	  }
	}
}
`, projectKey)

	resource.ParallelTest(t, resource.TestCase{
		PreCheck: func() {
			testAccPreCheck(t)
		},
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckProjectDestroy,
		Steps: []resource.TestStep{
			{
				// Create with both requirements enabled from scratch
				Config: testAccProjectViewReqCreateEnabled,
				Check: resource.ComposeTestCheckFunc(
					testAccCheckProjectExists(resourceName),
					resource.TestCheckResourceAttr(resourceName, KEY, projectKey),
					resource.TestCheckResourceAttr(resourceName, REQUIRE_VIEW_ASSOCIATION_FOR_NEW_FLAGS, "true"),
					resource.TestCheckResourceAttr(resourceName, REQUIRE_VIEW_ASSOCIATION_FOR_NEW_SEGMENTS, "true"),
				),
			},
			{
				// Import verifies the API actually holds true/true, not just state
				ResourceName:      resourceName,
				ImportState:       true,
				ImportStateVerify: true,
			},
			{
				// Dropping the attributes falls back to the default false and patches them off
				Config: testAccProjectViewReqCreateDisabled,
				Check: resource.ComposeTestCheckFunc(
					testAccCheckProjectExists(resourceName),
					resource.TestCheckResourceAttr(resourceName, REQUIRE_VIEW_ASSOCIATION_FOR_NEW_FLAGS, "false"),
					resource.TestCheckResourceAttr(resourceName, REQUIRE_VIEW_ASSOCIATION_FOR_NEW_SEGMENTS, "false"),
				),
			},
		},
	})
}

// testAccProjectIgnoredEnvironmentsConfig is the pattern of keeping one placeholder environment on the project,
// ignoring changes to environments, and managing other environments as separate launchdarkly_environment resources.
func testAccProjectIgnoredEnvironmentsConfig(projectKey, tags string, withSeparateEnv bool) string {
	separate := ""
	if withSeparateEnv {
		separate = `
resource "launchdarkly_environment" "separate" {
	project_key = launchdarkly_project.ignored_envs.key
	key         = "separate"
	name        = "Separate"
	color       = "AAAAAA"
}`
	}
	return fmt.Sprintf(`
resource "launchdarkly_project" "ignored_envs" {
	key  = "%s"
	name = "ignored environments project"
	tags = [%s]
	environments = {
		placeholder = {
			name  = "Placeholder"
			color = "000000"
		}
	}
	lifecycle {
		ignore_changes = [environments]
	}
}
%s
`, projectKey, tags, separate)
}

func testAccCheckEnvironmentDoesNotExist(projectKey, envKey string) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		client := mustTestAccClient()
		_, res, err := client.ld.EnvironmentsApi.GetEnvironment(client.ctx, projectKey, envKey).Execute()
		if isStatusNotFound(res) {
			return nil
		}
		if err != nil {
			return err
		}
		return fmt.Errorf("environment %q in project %q exists, but it was destroyed and must not be re-created", envKey, projectKey)
	}
}

// An environment destroyed in its own apply drops out of the project's state on the next refresh, and the next
// project change succeeds without touching it.
func TestAccProject_IgnoredEnvironmentDestroyedSeparately(t *testing.T) {
	projectKey := acctest.RandStringFromCharSet(10, acctest.CharSetAlphaNum)
	resourceName := "launchdarkly_project.ignored_envs"
	resource.ParallelTest(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckProjectDestroy,
		Steps: []resource.TestStep{
			{
				Config: testAccProjectIgnoredEnvironmentsConfig(projectKey, `"terraform"`, true),
				Check:  testAccCheckProjectExists(resourceName),
			},
			{
				Config: testAccProjectIgnoredEnvironmentsConfig(projectKey, `"terraform"`, false),
				Check:  testAccCheckEnvironmentDoesNotExist(projectKey, "separate"),
			},
			{
				Config: testAccProjectIgnoredEnvironmentsConfig(projectKey, `"terraform", "updated"`, false),
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr(resourceName, "tags.#", "2"),
					resource.TestCheckResourceAttr(resourceName, "environments.%", "1"),
					resource.TestCheckResourceAttrSet(resourceName, "environments.placeholder.api_key"),
					testAccCheckEnvironmentDoesNotExist(projectKey, "separate"),
				),
			},
		},
	})
}

// Destroying the separate environment and changing the project in one apply used to make the project update POST the
// just-destroyed environment again from the planned map (which ignore_changes makes equal to prior state), re-creating
// it with new SDK keys and then failing the apply with "inconsistent result after apply".
func TestAccProject_IgnoredEnvironmentDestroyedWithProjectUpdate(t *testing.T) {
	projectKey := acctest.RandStringFromCharSet(10, acctest.CharSetAlphaNum)
	resourceName := "launchdarkly_project.ignored_envs"
	resource.ParallelTest(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckProjectDestroy,
		Steps: []resource.TestStep{
			{
				Config: testAccProjectIgnoredEnvironmentsConfig(projectKey, `"terraform"`, true),
				Check:  testAccCheckProjectExists(resourceName),
			},
			{
				// Refresh so the project's state tracks the separate environment.
				Config: testAccProjectIgnoredEnvironmentsConfig(projectKey, `"terraform"`, true),
				Check:  resource.TestCheckResourceAttr(resourceName, "environments.%", "2"),
			},
			{
				Config: testAccProjectIgnoredEnvironmentsConfig(projectKey, `"terraform", "updated"`, false),
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr(resourceName, "tags.#", "2"),
					testAccCheckEnvironmentDoesNotExist(projectKey, "separate"),
				),
			},
			{
				// The next refresh drops the skipped environment from state; nothing else changes.
				Config: testAccProjectIgnoredEnvironmentsConfig(projectKey, `"terraform", "updated"`, false),
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr(resourceName, "environments.%", "1"),
					resource.TestCheckResourceAttrSet(resourceName, "environments.placeholder.api_key"),
					testAccCheckEnvironmentDoesNotExist(projectKey, "separate"),
				),
			},
		},
	})
}
