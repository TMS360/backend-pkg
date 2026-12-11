package samsara

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// pagedServer answers page i with bodies[i]; a body of "" answers 504.
func pagedServer(t *testing.T, bodies []string, paths *[]string) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*paths = append(*paths, r.URL.String())
		i := len(*paths) - 1
		if i >= len(bodies) || bodies[i] == "" {
			w.WriteHeader(http.StatusGatewayTimeout)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(bodies[i]))
	}))
	t.Cleanup(srv.Close)
	return &Client{httpClient: srv.Client(), host: srv.URL, apiKey: "k"}
}

// DEV-5425: plate, make, model, year and serial come with the vehicle list;
// a year sent as a number or as text reads the same.
func TestReadVehiclePagesReadsDetails(t *testing.T) {
	var paths []string
	c := pagedServer(t, []string{
		`{"data":[{"id":"1","name":"T-1","vin":"V1","licensePlate":"ABC1","make":"Volvo","model":"VNL","year":"2019","serial":"G1"}],"pagination":{"endCursor":"c1","hasNextPage":true}}`,
		`{"data":[{"id":"2","name":"T-2","vin":"","year":2021},{"id":"3","name":"T-3","year":null}],"pagination":{"endCursor":"","hasNextPage":false}}`,
	}, &paths)

	got, err := c.ReadVehiclePages(context.Background())
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("got %d vehicles", len(got))
	}
	first := got[0]
	if first.LicensePlate != "ABC1" || first.Make != "Volvo" || first.Model != "VNL" || first.Year != 2019 || first.Serial != "G1" {
		t.Errorf("first vehicle %+v", first)
	}
	if got[1].Year != 2021 || got[2].Year != 0 {
		t.Errorf("years %d %d", got[1].Year, got[2].Year)
	}
	if !strings.Contains(paths[0], "limit=512") || !strings.Contains(paths[1], "after=c1") {
		t.Errorf("paths %v", paths)
	}
}

// DEV-5425: a page that fails keeps the vehicles already read and returns the error.
func TestReadVehiclePagesKeepsPagesBeforeFailure(t *testing.T) {
	var paths []string
	c := pagedServer(t, []string{
		`{"data":[{"id":"1","vin":"V1"},{"id":"2","vin":"V2"}],"pagination":{"endCursor":"c1","hasNextPage":true}}`,
		"",
	}, &paths)

	got, err := c.ReadVehiclePages(context.Background())
	if err == nil {
		t.Fatal("want the page error")
	}
	if len(got) != 2 {
		t.Fatalf("want the 2 vehicles of page 1, got %d", len(got))
	}
}

// DEV-5425: the trailer list reads serial and plate and pages like vehicles.
func TestReadTrailerPages(t *testing.T) {
	var paths []string
	c := pagedServer(t, []string{
		`{"data":[{"id":"t1","name":"TR-1","trailerSerialNumber":"S1","licensePlate":"P1"}],"pagination":{"endCursor":"x","hasNextPage":true}}`,
		`{"data":[{"id":"t2","name":"TR-2"}],"pagination":{"hasNextPage":false}}`,
	}, &paths)

	got, err := c.ReadTrailerPages(context.Background())
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(got) != 2 || got[0].SerialNumber != "S1" || got[0].LicensePlate != "P1" || got[1].Name != "TR-2" {
		t.Fatalf("trailers %+v", got)
	}
	if !strings.HasPrefix(paths[0], "/fleet/trailers?") {
		t.Errorf("path %q", paths[0])
	}
}

// DEV-5425: a key without the trailer scope comes back as a capability error,
// with Samsara's own wording, so the caller can name the missing permission.
func TestReadTrailerPagesRefusal(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"Missing scope: Read Trailers"}`))
	}))
	t.Cleanup(srv.Close)
	c := &Client{httpClient: srv.Client(), host: srv.URL, apiKey: "k"}

	_, err := c.ReadTrailerPages(context.Background())
	if !IsCapabilityError(err) {
		t.Fatalf("want a capability error, got %v", err)
	}
	if RefusalMessage(err) != "Missing scope: Read Trailers" {
		t.Errorf("message %q", RefusalMessage(err))
	}
}
