package launchdarkly

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

func teamMemberValidateConfig(t *testing.T, role, customRoles tftypes.Value) *resource.ValidateConfigResponse {
	t.Helper()
	ctx := context.Background()

	schemaResp := &resource.SchemaResponse{}
	(&TeamMemberResource{}).Schema(ctx, resource.SchemaRequest{}, schemaResp)
	if schemaResp.Diagnostics.HasError() {
		t.Fatalf("schema: %v", schemaResp.Diagnostics)
	}

	objType, ok := schemaResp.Schema.Type().TerraformType(ctx).(tftypes.Object)
	if !ok {
		t.Fatalf("schema type is not an object")
	}
	values := make(map[string]tftypes.Value, len(objType.AttributeTypes))
	for name, typ := range objType.AttributeTypes {
		values[name] = tftypes.NewValue(typ, nil)
	}
	values["email"] = tftypes.NewValue(tftypes.String, "member@example.com")
	values["role"] = role
	values["custom_roles"] = customRoles

	req := resource.ValidateConfigRequest{
		Config: tfsdk.Config{
			Raw:    tftypes.NewValue(objType, values),
			Schema: schemaResp.Schema,
		},
	}
	resp := &resource.ValidateConfigResponse{}
	teamMemberRoleOrCustomRolesValidator{}.ValidateResource(ctx, req, resp)
	return resp
}

func TestTeamMemberRoleOrCustomRolesValidator(t *testing.T) {
	setType := tftypes.Set{ElementType: tftypes.String}

	cases := []struct {
		name        string
		role        tftypes.Value
		customRoles tftypes.Value
		wantErr     bool
	}{
		{
			name:        "role set",
			role:        tftypes.NewValue(tftypes.String, "writer"),
			customRoles: tftypes.NewValue(setType, nil),
		},
		{
			name:        "custom roles set",
			role:        tftypes.NewValue(tftypes.String, nil),
			customRoles: tftypes.NewValue(setType, []tftypes.Value{tftypes.NewValue(tftypes.String, "custom")}),
		},
		{
			name:        "role unknown, as for a for_each resource during validation",
			role:        tftypes.NewValue(tftypes.String, tftypes.UnknownValue),
			customRoles: tftypes.NewValue(setType, nil),
		},
		{
			name:        "custom roles unknown",
			role:        tftypes.NewValue(tftypes.String, nil),
			customRoles: tftypes.NewValue(setType, tftypes.UnknownValue),
		},
		{
			name:        "neither set",
			role:        tftypes.NewValue(tftypes.String, nil),
			customRoles: tftypes.NewValue(setType, nil),
			wantErr:     true,
		},
		{
			name:        "empty role and empty custom roles",
			role:        tftypes.NewValue(tftypes.String, ""),
			customRoles: tftypes.NewValue(setType, []tftypes.Value{}),
			wantErr:     true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := teamMemberValidateConfig(t, tc.role, tc.customRoles)
			if got := resp.Diagnostics.HasError(); got != tc.wantErr {
				t.Fatalf("HasError() = %v, want %v: %v", got, tc.wantErr, resp.Diagnostics)
			}
		})
	}
}
