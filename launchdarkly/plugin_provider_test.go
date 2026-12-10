package launchdarkly

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	ldapi "github.com/launchdarkly/api-client-go/v25"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newPluginProviderConfigureRequest(t *testing.T, maxConcurrency int64) provider.ConfigureRequest {
	t.Helper()
	return newPluginProviderConfigureRequestWithHost(t, "https://test.com", maxConcurrency)
}

func newPluginProviderConfigureRequestWithHost(t *testing.T, apiHost string, maxConcurrency int64) provider.ConfigureRequest {
	t.Helper()
	pluginProvider := NewPluginProvider("test")()
	schemaResponse := provider.SchemaResponse{}
	pluginProvider.Schema(context.Background(), provider.SchemaRequest{}, &schemaResponse)

	return provider.ConfigureRequest{
		Config: tfsdk.Config{
			Raw: tftypes.NewValue(tftypes.Object{
				AttributeTypes: map[string]tftypes.Type{
					API_HOST:                 tftypes.String,
					ACCESS_TOKEN:             tftypes.String,
					OAUTH_TOKEN:              tftypes.String,
					HTTP_TIMEOUT:             tftypes.Number,
					MAX_CONCURRENCY:          tftypes.Number,
					ARCHIVE_FLAGS_ON_DESTROY: tftypes.Bool,
				},
			}, map[string]tftypes.Value{
				API_HOST:                 tftypes.NewValue(tftypes.String, apiHost),
				ACCESS_TOKEN:             tftypes.NewValue(tftypes.String, "test-token"),
				HTTP_TIMEOUT:             tftypes.NewValue(tftypes.Number, 0),
				OAUTH_TOKEN:              tftypes.NewValue(tftypes.String, ""),
				MAX_CONCURRENCY:          tftypes.NewValue(tftypes.Number, maxConcurrency),
				ARCHIVE_FLAGS_ON_DESTROY: tftypes.NewValue(tftypes.Bool, nil),
			}),
			Schema: schemaResponse.Schema,
		},
	}
}

func TestPluginProviderParsesApiHostWithoutScheme(t *testing.T) {
	pluginProvider := NewPluginProvider("test")()
	ctx := context.Background()

	configureResp := provider.ConfigureResponse{}
	pluginProvider.Configure(ctx, newPluginProviderConfigureRequest(t, 0), &configureResp)
	require.Len(t, configureResp.Diagnostics, 0)

	assert.Equal(t, configureResp.ResourceData.(*Client).apiHost, "test.com")
}

func TestPluginProviderConfigureAPIHostScheme(t *testing.T) {
	tests := []struct {
		apiHost     string
		wantAPIHost string
		wantScheme  string
		wantHost    string
	}{
		{"test.com", "test.com", "https", "test.com"},
		{"https://test.com", "test.com", "https", "test.com"},
		{"http://localhost:8090", "http://localhost:8090", "http", "localhost:8090"},
	}
	for _, tt := range tests {
		t.Run(tt.apiHost, func(t *testing.T) {
			pluginProvider := NewPluginProvider("test")()
			configureResp := provider.ConfigureResponse{}
			pluginProvider.Configure(context.Background(), newPluginProviderConfigureRequestWithHost(t, tt.apiHost, 0), &configureResp)
			require.Len(t, configureResp.Diagnostics, 0)

			client := configureResp.ResourceData.(*Client)
			assert.Equal(t, tt.wantAPIHost, client.apiHost)
			for _, ld := range []*ldapi.APIClient{client.ld, client.ld404Retry} {
				assert.Equal(t, tt.wantScheme, ld.GetConfig().Scheme)
				assert.Equal(t, tt.wantHost, ld.GetConfig().Host)
			}
			assert.Equal(t, tt.wantScheme+"://"+tt.wantHost+"/api/v2/projects/p", buildProjectURL(client.apiHost, "p"))
		})
	}
}

func TestPluginProviderMaxConcurrency(t *testing.T) {
	t.Run("accepts a value greater than 1", func(t *testing.T) {
		pluginProvider := NewPluginProvider("test")()
		configureResp := provider.ConfigureResponse{}
		pluginProvider.Configure(context.Background(), newPluginProviderConfigureRequest(t, 10), &configureResp)
		require.Len(t, configureResp.Diagnostics, 0)
		assert.NotNil(t, configureResp.ResourceData)
	})

	t.Run("rejects a negative value", func(t *testing.T) {
		pluginProvider := NewPluginProvider("test")()
		configureResp := provider.ConfigureResponse{}
		pluginProvider.Configure(context.Background(), newPluginProviderConfigureRequest(t, -1), &configureResp)
		require.True(t, configureResp.Diagnostics.HasError())
	})
}
