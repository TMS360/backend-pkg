package tests

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/TMS360/backend-pkg/client/fmcsa"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestFMCSACheckCompanyByMC_PreservesSearchedSecondaryMC verifies that
// CheckCompanyByMC keeps the matched second/third MC from SearchByMC even when
// the subsequent DOT verification lookup returns the stored primary MC.
func TestFMCSACheckCompanyByMC_PreservesSearchedSecondaryMC(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/brokers":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{
					{
						"dot_number":       2222222,
						"legal_name":       "Dual Docket Logistics LLC",
						"entity_type":      "BROKER",
						"is_broker":        true,
						"mc_number":        "MC-998877",
						"operating_status": "AUTHORIZED FOR BROKER",
					},
				},
			})
		case "/api/v1/companies/2222222":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"dot_number":         2222222,
				"legal_name":         "Dual Docket Logistics LLC",
				"entity_type":        "BROKER",
				"is_broker":          true,
				"mc_number":          "MC-111111",
				"operating_status":   "AUTHORIZED FOR BROKER",
				"allowed_to_operate": true,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	api := fmcsa.NewClient(srv.URL, "test-key")
	ctx := fmcsa.WithSystemAuth(context.Background())

	got, err := api.CheckCompanyByMC(ctx, "998877", "broker")
	require.NoError(t, err)
	assert.Equal(t, 2222222, got.DotNumber)
	assert.Equal(t, "MC-998877", got.McNumber, "must preserve searched secondary MC")

	// DOT lookup still returns the stored primary MC unchanged.
	byDot, err := api.CheckCompanyByDOT(ctx, "2222222", "broker")
	require.NoError(t, err)
	assert.Equal(t, "MC-111111", byDot.McNumber, "DOT lookup must keep primary MC")
}
