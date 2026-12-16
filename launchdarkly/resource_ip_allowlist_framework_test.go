package launchdarkly

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	ldapi "github.com/launchdarkly/api-client-go/v27"
	"github.com/stretchr/testify/require"
)

func TestIPAllowlistEntryReadPagination(t *testing.T) {
	const entryCount = 121
	entries := make([]ldapi.IpAllowlistEntryResponse, entryCount)
	for i := range entries {
		entries[i] = ldapi.IpAllowlistEntryResponse{
			Id:        strconv.Itoa(i + 1),
			IpAddress: fmt.Sprintf("192.0.2.%d", i+1),
		}
	}
	oldest := entries[len(entries)-1]

	for _, tc := range []struct {
		name       string
		paginated  bool
		totalCount bool
		shift      bool
		listings   int32
	}{
		{name: "with total count", paginated: true, totalCount: true, listings: 1},
		{name: "unpaginated", listings: 1},
		{name: "without total count", paginated: true, listings: 1},
		{name: "entries shift between pages", paginated: true, totalCount: true, shift: true, listings: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var listings atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/api/v2/account/ip-allowlist":
					result := ldapi.NewIpAllowlistResponse(false, false, entries)
					if tc.paginated {
						limit, offset := 20, 0
						if raw := r.URL.Query().Get("limit"); raw != "" {
							limit, _ = strconv.Atoi(raw)
						}
						if raw := r.URL.Query().Get("offset"); raw != "" {
							offset, _ = strconv.Atoi(raw)
						}
						if limit <= 0 || limit > 100 || offset < 0 || offset > len(entries) {
							t.Errorf("invalid pagination query: %s", r.URL.RawQuery)
							w.WriteHeader(http.StatusBadRequest)
							return
						}
						if tc.totalCount {
							result.SetTotalCount(entryCount)
						}
						if offset == 0 {
							listings.Add(1)
						}
						end := min(offset+limit, len(entries))
						if tc.shift && listings.Load() == 1 && offset > 0 {
							offset--
							end--
						}
						result.Entries = entries[offset:end]
					} else {
						listings.Add(1)
					}
					if err := json.NewEncoder(w).Encode(result); err != nil {
						t.Error(err)
					}
				case r.Method == http.MethodPost && r.URL.Path == "/api/v2/account/ip-allowlist":
					w.WriteHeader(http.StatusConflict)
					if _, err := fmt.Fprint(w, `{"code":"optimistic_locking_error","message":"Conflict creating IP allowlist entry"}`); err != nil {
						t.Error(err)
					}
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(server.Close)
			client, err := newClient("test-token", server.URL, false, DEFAULT_HTTP_TIMEOUT_S, DEFAULT_MAX_CONCURRENCY)
			require.NoError(t, err)

			ctx := context.Background()
			entryResource := &IPAllowlistEntryResource{client: client}
			schemaResp := resource.SchemaResponse{}
			entryResource.Schema(ctx, resource.SchemaRequest{}, &schemaResp)
			state := tfsdk.State{Schema: schemaResp.Schema}
			model := IPAllowlistEntryResourceModel{
				ID:          types.StringValue(oldest.Id),
				IPAddress:   types.StringValue(oldest.IpAddress),
				Description: types.StringValue(""),
			}
			require.Empty(t, state.Set(ctx, &model))
			readResp := resource.ReadResponse{State: state}
			entryResource.Read(ctx, resource.ReadRequest{State: state}, &readResp)
			require.Empty(t, readResp.Diagnostics)

			if readResp.State.Raw.IsNull() {
				plan := tfsdk.Plan{Schema: schemaResp.Schema}
				model.ID = types.StringUnknown()
				require.Empty(t, plan.Set(ctx, &model))
				createResp := resource.CreateResponse{State: tfsdk.State{Schema: schemaResp.Schema}}
				entryResource.Create(ctx, resource.CreateRequest{Plan: plan}, &createResp)
				t.Fatalf("refresh removed an existing entry; attempted recreation returned: %v", createResp.Diagnostics)
			}

			var refreshed IPAllowlistEntryResourceModel
			require.Empty(t, readResp.State.Get(ctx, &refreshed))
			require.Equal(t, model, refreshed)
			require.Equal(t, tc.listings, listings.Load())
		})
	}
}
