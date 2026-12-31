package samsara

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

// newAlertTestClient поднимает фейковую Samsara и отдаёт клиент, который в неё смотрит.
// handler получает запросы как есть — тесты проверяют в том числе путь с курсором.
func newAlertTestClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()

	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	return &Client{
		httpClient: srv.Client(),
		host:       srv.URL,
		apiKey:     "SECRET-KEY-DO-NOT-LOG",
	}
}

// TestTriggerTypeIDsMatchSamsaraDocs пиннит те id, которые мы реально отправляем в
// Samsara. Раньше пять из них были неверными, и заметить это было нечем: неверный
// id принимается API молча, а алерт просто ловит не то. DEV-1989.
func TestTriggerTypeIDsMatchSamsaraDocs(t *testing.T) {
	want := map[string]struct {
		got  int
		name string
	}{
		"TriggerTypeMovement":        {TriggerTypeMovement, "Asset starts moving"},
		"TriggerTypeInsideGeofence":  {TriggerTypeInsideGeofence, "Inside Geofence"},
		"TriggerTypeEngineIdle":      {TriggerTypeEngineIdle, "Vehicle Engine Idle"},
		"TriggerTypeOutsideGeofence": {TriggerTypeOutsideGeofence, "Outside Geofence"},
		"TriggerTypeEngineOn":        {TriggerTypeEngineOn, "Asset Engine On"},
		"TriggerTypeEngineOff":       {TriggerTypeEngineOff, "Asset Engine Off"},
		"TriggerTypeHarshEvent":      {TriggerTypeHarshEvent, "Harsh Event"},
		"TriggerTypeFaultCode":       {TriggerTypeFaultCode, "Fault Code"},
	}
	expect := map[string]int{
		"TriggerTypeMovement":        1013,
		"TriggerTypeInsideGeofence":  1014,
		"TriggerTypeEngineIdle":      1019,
		"TriggerTypeOutsideGeofence": 1020,
		"TriggerTypeEngineOn":        1021,
		"TriggerTypeEngineOff":       1022,
		"TriggerTypeHarshEvent":      1023,
		"TriggerTypeFaultCode":       1029,
	}

	for constName, w := range want {
		if w.got != expect[constName] {
			t.Errorf("%s = %d, а %q у Samsara это %d", constName, w.got, w.name, expect[constName])
		}
	}

	// Отдельно: idle и геозона не должны снова разъехаться друг с другом.
	if TriggerTypeEngineIdle == TriggerTypeOutsideGeofence {
		t.Fatal("EngineIdle и OutsideGeofence не могут быть одним id")
	}
}

func TestGetAllAlertConfigurations_WalksEveryPage(t *testing.T) {
	calls := 0
	client := newAlertTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if got := r.URL.Path; got != "/alerts/configurations" {
			t.Errorf("путь = %q, ожидали /alerts/configurations", got)
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Query().Get("after") {
		case "":
			_, _ = w.Write([]byte(`{"data":[{"id":"a","name":"[TMS360] alert 1023"}],
				"pagination":{"endCursor":"cur-2","hasNextPage":true}}`))
		case "cur-2":
			_, _ = w.Write([]byte(`{"data":[{"id":"b","name":"Idle > 15 min"}],
				"pagination":{"endCursor":"","hasNextPage":false}}`))
		default:
			t.Errorf("неожиданный курсор %q", r.URL.Query().Get("after"))
		}
	})

	got, err := client.GetAllAlertConfigurations(context.Background())
	if err != nil {
		t.Fatalf("GetAllAlertConfigurations: %v", err)
	}
	if calls != 2 {
		t.Fatalf("запросов = %d, ожидали 2 (две страницы)", calls)
	}
	if len(got) != 2 || got[0].ID != "a" || got[1].ID != "b" {
		t.Fatalf("страницы склеены неверно: %+v", got)
	}
}

// Samsara может отдать hasNextPage:true с пустым курсором. Без защиты это вечный цикл.
func TestGetAllAlertConfigurations_StopsOnEmptyCursor(t *testing.T) {
	calls := 0
	client := newAlertTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		calls++
		if calls > 3 {
			t.Fatal("зациклились на пустом курсоре")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"a"}],"pagination":{"endCursor":"","hasNextPage":true}}`))
	})

	if _, err := client.GetAllAlertConfigurations(context.Background()); err != nil {
		t.Fatalf("GetAllAlertConfigurations: %v", err)
	}
	if calls != 1 {
		t.Fatalf("запросов = %d, ожидали 1", calls)
	}
}

// alertAccount is a stand-in for an account with only the documented alert
// routes: GET, PATCH and DELETE on /alerts/configurations, the id in the query or
// the body. Any other address answers 404, as the real API does.
type alertAccount struct {
	alerts  []AlertConfiguration
	noRoute bool // DELETE is not served: 404 although the alert is there
	noList  bool
}

func (a *alertAccount) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/alerts/configurations" || (r.Method == http.MethodDelete && a.noRoute) || (r.Method == http.MethodGet && a.noList) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	at := func(id string) int {
		return slices.IndexFunc(a.alerts, func(c AlertConfiguration) bool { return c.ID == id })
	}
	switch r.Method {
	case http.MethodGet:
		var page AlertConfigurationListResponse
		for _, c := range a.alerts {
			if ids := r.URL.Query().Get("ids"); ids == "" || ids == c.ID {
				page.Data = append(page.Data, c)
			}
		}
		_ = json.NewEncoder(w).Encode(page)
	case http.MethodPatch:
		var body struct{ ID, Name string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		i := at(body.ID)
		if i < 0 {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		a.alerts[i].Name = body.Name
		_ = json.NewEncoder(w).Encode(AlertConfigurationResponse{Data: a.alerts[i]})
	case http.MethodDelete:
		i := at(r.URL.Query().Get("id"))
		if i < 0 {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		a.alerts = slices.Delete(a.alerts, i, i+1)
		w.WriteHeader(http.StatusNoContent)
	}
}

func alertTo(id string, webhookIDs ...string) AlertConfiguration {
	return AlertConfiguration{ID: id, Name: "[TMS360] alert 1023", Actions: []AlertAction{{
		ActionTypeID: ActionTypeWebhook,
		ActionParams: map[string]interface{}{"webhooks": map[string]interface{}{"webhookIds": webhookIDs}},
	}}}
}

func TestDeleteAlertConfiguration(t *testing.T) {
	own := []string{"wh-own", "wh-own-before"}
	cases := []struct {
		name    string
		account alertAccount
		alert   AlertConfiguration
		left    int
		wantErr bool
		refused bool
	}{
		{name: "own alert", account: alertAccount{alerts: []AlertConfiguration{alertTo("a", "wh-own"), alertTo("b", "wh-own")}}, alert: alertTo("a", "wh-own"), left: 1},
		{name: "own alert, earlier webhook", account: alertAccount{alerts: []AlertConfiguration{alertTo("a", "wh-own-before")}}, alert: alertTo("a", "wh-own-before")},
		{name: "already gone", alert: alertTo("a", "wh-own")},
		{name: "404 but still there", account: alertAccount{alerts: []AlertConfiguration{alertTo("a", "wh-own")}, noRoute: true}, alert: alertTo("a", "wh-own"), left: 1, wantErr: true},
		{name: "404 and no list either", account: alertAccount{noList: true}, alert: alertTo("a", "wh-own"), wantErr: true},
		{name: "same name, another webhook", account: alertAccount{alerts: []AlertConfiguration{alertTo("a", "wh-other")}}, alert: alertTo("a", "wh-other"), left: 1, wantErr: true, refused: true},
		{name: "own and another webhook", account: alertAccount{alerts: []AlertConfiguration{alertTo("a", "wh-own", "wh-other")}}, alert: alertTo("a", "wh-own", "wh-other"), left: 1, wantErr: true, refused: true},
		{name: "no webhook", account: alertAccount{alerts: []AlertConfiguration{{ID: "a"}}}, alert: AlertConfiguration{ID: "a"}, left: 1, wantErr: true, refused: true},
		{name: "no id", alert: alertTo("", "wh-own"), wantErr: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			client := newAlertTestClient(t, c.account.serve)

			err := client.DeleteAlertConfiguration(context.Background(), c.alert, own)

			if (err != nil) != c.wantErr || errors.Is(err, ErrAlertNotOwned) != c.refused {
				t.Fatalf("err = %v, want error %v, refused %v", err, c.wantErr, c.refused)
			}
			if errors.Is(err, ErrNotFound) {
				t.Fatalf("a failed delete must not read as not found: %v", err)
			}
			if len(c.account.alerts) != c.left {
				t.Fatalf("alerts left = %d, want %d", len(c.account.alerts), c.left)
			}
		})
	}
}

func TestDeleteAlertConfiguration_500StillFails(t *testing.T) {
	client := newAlertTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})

	if err := client.DeleteAlertConfiguration(context.Background(), alertTo("boom", "wh-own"), []string{"wh-own"}); err == nil {
		t.Fatal("500 должен возвращать ошибку")
	}
}

// An alert with anything on it that is not a plain webhook action to the caller's
// own webhooks is neither changed nor deleted. The actions are JSON, as read.
func TestAlertWithOtherActionsIsLeftAlone(t *testing.T) {
	const own = `{"actionTypeId":4,"actionParams":{"webhooks":{"webhookIds":["wh-own"]}}}`
	cases := map[string]struct {
		actions string
		owned   bool
	}{
		"own webhook":                 {own, true},
		"own webhook twice":           {own + "," + own, true},
		"plus e-mail":                 {own + `,{"actionTypeId":1,"actionParams":{"recipients":[{"type":"email"}]}}`, false},
		"e-mail first":                {`{"actionTypeId":1,"actionParams":{"recipients":[{"type":"email"}]}},` + own, false},
		"plus SMS":                    {own + `,{"actionTypeId":2,"actionParams":{}}`, false},
		"plus unknown type":           {own + `,{"actionTypeId":99,"actionParams":{"other":true}}`, false},
		"unknown type, own id":        {`{"actionTypeId":99,"actionParams":{"webhooks":{"webhookIds":["wh-own"]}}}`, false},
		"no type":                     {`{"actionParams":{"webhooks":{"webhookIds":["wh-own"]}}}`, false},
		"plus webhook without params": {own + `,{"actionTypeId":4}`, false},
		"webhooks is not an object":   {`{"actionTypeId":4,"actionParams":{"webhooks":["wh-own"]}}`, false},
		"list missing":                {`{"actionTypeId":4,"actionParams":{"webhooks":{}}}`, false},
		"list empty":                  {`{"actionTypeId":4,"actionParams":{"webhooks":{"webhookIds":[]}}}`, false},
		"list null":                   {`{"actionTypeId":4,"actionParams":{"webhooks":{"webhookIds":null}}}`, false},
		"list is a text":              {`{"actionTypeId":4,"actionParams":{"webhooks":{"webhookIds":"wh-own"}}}`, false},
		"empty id":                    {`{"actionTypeId":4,"actionParams":{"webhooks":{"webhookIds":["wh-own",""]}}}`, false},
		"number id":                   {`{"actionTypeId":4,"actionParams":{"webhooks":{"webhookIds":["wh-own",7]}}}`, false},
		"null id":                     {`{"actionTypeId":4,"actionParams":{"webhooks":{"webhookIds":["wh-own",null]}}}`, false},
		"no actions":                  {``, false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			var alert AlertConfiguration
			if err := json.Unmarshal([]byte(`{"id":"a","name":"before","actions":[`+c.actions+`]}`), &alert); err != nil {
				t.Fatal(err)
			}
			account := alertAccount{alerts: []AlertConfiguration{alert}}
			client := newAlertTestClient(t, account.serve)
			ownIDs := []string{"wh-own", ""} // an empty own id must not open the check

			_, updateErr := client.UpdateAlertConfiguration(context.Background(), alert, ownIDs, map[string]interface{}{"name": "after"})
			if errors.Is(updateErr, ErrAlertNotOwned) == c.owned || (account.alerts[0].Name == "after") != c.owned {
				t.Fatalf("update: err = %v, name = %q, owned %v", updateErr, account.alerts[0].Name, c.owned)
			}
			deleteErr := client.DeleteAlertConfiguration(context.Background(), alert, ownIDs)
			if errors.Is(deleteErr, ErrAlertNotOwned) == c.owned || (len(account.alerts) == 0) != c.owned {
				t.Fatalf("delete: err = %v, left %d, owned %v", deleteErr, len(account.alerts), c.owned)
			}
		})
	}
}

func TestGetAndUpdateAlertConfiguration_UseTheDocumentedRoutes(t *testing.T) {
	account := alertAccount{alerts: []AlertConfiguration{alertTo("a", "wh-own"), alertTo("b", "wh-own")}}
	client := newAlertTestClient(t, account.serve)
	updates := map[string]interface{}{"name": "renamed"}

	if _, err := client.UpdateAlertConfiguration(context.Background(), account.alerts[1], []string{"wh-own"}, updates); err != nil {
		t.Fatalf("update: %v", err)
	}
	if len(updates) != 1 {
		t.Fatalf("the caller's map was changed: %v", updates)
	}
	got, err := client.GetAlertConfiguration(context.Background(), "b")
	if err != nil || got.Name != "renamed" || len(account.alerts) != 2 {
		t.Fatalf("got %+v, %v; alerts %d", got, err, len(account.alerts))
	}
	if _, err := client.GetAlertConfiguration(context.Background(), "gone"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

func TestGetAllVehicles_WalksEveryPage(t *testing.T) {
	calls := 0
	client := newAlertTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("after") == "" {
			_, _ = w.Write([]byte(`{"data":[{"id":"1","name":"T-1","vin":"VIN1"}],
				"pagination":{"endCursor":"p2","hasNextPage":true}}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"2","name":"T-2","vin":"VIN2"}],
			"pagination":{"endCursor":"","hasNextPage":false}}`))
	})

	got, err := client.GetAllVehicles(context.Background())
	if err != nil {
		t.Fatalf("GetAllVehicles: %v", err)
	}
	if calls != 2 || len(got) != 2 || got[1].Vin != "VIN2" {
		t.Fatalf("страницы машин склеены неверно (%d запросов): %+v", calls, got)
	}
}
