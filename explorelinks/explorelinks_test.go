package explorelinks

import "testing"

func TestCatalogCompleteness(t *testing.T) {
	if len(AllRecordTypes) != len(Records) {
		t.Fatalf("AllRecordTypes (%d) != Records (%d)", len(AllRecordTypes), len(Records))
	}
	for _, r := range AllRecordTypes {
		meta, ok := Records[r]
		if !ok {
			t.Fatalf("missing Records entry for %s", r)
		}
		if meta.Service == "" || meta.Permission == "" {
			t.Fatalf("incomplete Records entry for %s: %+v", r, meta)
		}
	}

	// Every ordered pair of distinct record types must have a fixed path whose
	// consecutive steps are backed by a declared edge.
	for _, from := range AllRecordTypes {
		for _, to := range AllRecordTypes {
			p, ok := Path(from, to)
			if !ok {
				t.Fatalf("missing path %s -> %s", from, to)
			}
			if from == to {
				if len(p) != 1 || p[0] != from {
					t.Fatalf("identity path %s = %v", from, p)
				}
				continue
			}
			if len(p) < 2 || p[0] != from || p[len(p)-1] != to {
				t.Fatalf("invalid path %s -> %s: %v", from, to, p)
			}
			for i := 0; i < len(p)-1; i++ {
				e, found := FindEdge(p[i], p[i+1])
				if !found {
					t.Fatalf("path %s -> %s has undeclared hop %s -> %s", from, to, p[i], p[i+1])
				}
				if e.From != p[i] || e.To != p[i+1] || e.Hop == "" || e.Service == "" {
					t.Fatalf("bad edge for hop %s -> %s: %+v", p[i], p[i+1], e)
				}
			}
		}
	}
}

func TestDatedEdges(t *testing.T) {
	datedPairs := map[[2]RecordType]bool{
		{RecordOwner, RecordTruck}:             true,
		{RecordTruck, RecordOwner}:             true,
		{RecordTruck, RecordDriver}:            true,
		{RecordDriver, RecordTruck}:            true,
		{RecordTruck, RecordTrailer}:           true,
		{RecordTrailer, RecordTruck}:           true,
		{RecordDriver, RecordTrailer}:          true,
		{RecordTrailer, RecordDriver}:          true,
		{RecordDispatchTeam, RecordOfficeUser}: true,
		{RecordOfficeUser, RecordDispatchTeam}: true,
		{RecordTruck, RecordDispatchTeam}:      true,
		{RecordDispatchTeam, RecordTruck}:      true,
	}
	for _, e := range Edges {
		want := datedPairs[[2]RecordType{e.From, e.To}]
		if e.Dated != want {
			t.Errorf("edge %s -> %s Dated=%v, want %v", e.From, e.To, e.Dated, want)
		}
	}
}

func TestPathForViewerRespectsPermissions(t *testing.T) {
	// User without accounting.pay_statements.view cannot reach statement types
	// and never walks through them, while other types still work.
	noAccounting := func(r RecordType) bool {
		return Permission(r) != "accounting.pay_statements.view"
	}

	visible := VisibleTypes(noAccounting)
	if len(visible) != 24 {
		t.Fatalf("visible without pay_statements = %v, want 24 types", visible)
	}
	for _, r := range visible {
		if r == RecordDriverStatement || r == RecordOwnerStatement || r == RecordDispatcherStatement || r == RecordToll {
			t.Fatalf("statement/toll type %s leaked into VisibleTypes", r)
		}
	}

	// User without accounting.invoices.view sees no INVOICE type and has no path to it.
	noInvoices := func(r RecordType) bool {
		return Permission(r) != "accounting.invoices.view"
	}
	for _, r := range VisibleTypes(noInvoices) {
		if r == RecordInvoice {
			t.Fatalf("INVOICE leaked into VisibleTypes without accounting.invoices.view")
		}
	}
	if _, ok := PathForViewer(RecordCustomer, RecordInvoice, noInvoices); ok {
		t.Fatal("expected no path to INVOICE without accounting.invoices.view")
	}

	// Phase 3 permission gates and canonical paths (DEV-4681).
	noBalance := func(r RecordType) bool {
		return Permission(r) != "drivers.balance.view"
	}
	for _, r := range VisibleTypes(noBalance) {
		if r == RecordEscrow {
			t.Fatalf("ESCROW leaked into VisibleTypes without drivers.balance.view")
		}
	}
	if _, ok := PathForViewer(RecordDriver, RecordEscrow, noBalance); ok {
		t.Fatal("expected no path to ESCROW without drivers.balance.view")
	}
	if p, ok := Path(RecordDriver, RecordEscrow); !ok || len(p) != 2 || p[0] != RecordDriver || p[1] != RecordEscrow {
		t.Fatalf("expected DRIVER -> ESCROW, got %v (ok=%v)", p, ok)
	}

	noTasks := func(r RecordType) bool {
		return Permission(r) != "tasks.tasks.view"
	}
	for _, r := range VisibleTypes(noTasks) {
		if r == RecordFailure {
			t.Fatalf("FAILURE leaked into VisibleTypes without tasks.tasks.view")
		}
	}
	if _, ok := PathForViewer(RecordShipment, RecordFailure, noTasks); ok {
		t.Fatal("expected no path to FAILURE without tasks.tasks.view")
	}
	if p, ok := Path(RecordCustomer, RecordFailure); !ok || len(p) != 3 || p[0] != RecordCustomer || p[1] != RecordShipment || p[2] != RecordFailure {
		t.Fatalf("expected CUSTOMER -> SHIPMENT -> FAILURE, got %v (ok=%v)", p, ok)
	}

	// Phase 2 canonical paths (DEV-4675).
	if p, ok := Path(RecordTruck, RecordTrailer); !ok || len(p) != 2 || p[0] != RecordTruck || p[1] != RecordTrailer {
		t.Fatalf("expected TRUCK -> TRAILER, got %v (ok=%v)", p, ok)
	}
	if p, ok := Path(RecordCustomer, RecordInvoice); !ok || len(p) != 3 || p[0] != RecordCustomer || p[1] != RecordShipment || p[2] != RecordInvoice {
		t.Fatalf("expected CUSTOMER -> SHIPMENT -> INVOICE, got %v (ok=%v)", p, ok)
	}
	if p, ok := Path(RecordOwner, RecordShipment); !ok || len(p) != 4 || p[0] != RecordOwner || p[1] != RecordTruck || p[2] != RecordTrip || p[3] != RecordShipment {
		t.Fatalf("expected OWNER -> TRUCK -> TRIP -> SHIPMENT, got %v (ok=%v)", p, ok)
	}

	if _, ok := PathForViewer(RecordOwner, RecordDriverStatement, noAccounting); ok {
		t.Fatal("expected no path to DRIVER_STATEMENT without accounting permission")
	}
	if p, ok := PathForViewer(RecordOwner, RecordTrip, noAccounting); !ok || len(p) != 3 {
		t.Fatalf("expected OWNER -> TRUCK -> TRIP, got %v (ok=%v)", p, ok)
	}

	// User without trips cannot walk OWNER -> TRUCK -> TRIP -> DRIVER_STATEMENT,
	// nor can they walk through TRIP to get from TRUCK to DRIVER_STATEMENT if
	// DRIVER is readable: BFS finds TRUCK -> DRIVER -> DRIVER_STATEMENT.
	noTrips := func(r RecordType) bool {
		return r != RecordTrip
	}
	p, ok := PathForViewer(RecordTruck, RecordDriverStatement, noTrips)
	if !ok {
		t.Fatal("expected fallback path avoiding unreadable TRIP")
	}
	for _, step := range p {
		if step == RecordTrip {
			t.Fatalf("path %v stepped through unreadable TRIP", p)
		}
	}

	// Phase 5 permission gates and paths (DEV-6138).
	noClaims := func(r RecordType) bool {
		return Permission(r) != "claims_view"
	}
	for _, r := range VisibleTypes(noClaims) {
		if r == RecordClaim {
			t.Fatalf("CLAIM leaked into VisibleTypes without claims_view")
		}
	}
	if _, ok := PathForViewer(RecordShipment, RecordClaim, noClaims); ok {
		t.Fatal("expected no path to CLAIM without claims_view")
	}
	for _, from := range AllRecordTypes {
		for _, to := range AllRecordTypes {
			if path, ok := PathForViewer(from, to, noClaims); ok {
				for _, step := range path {
					if step == RecordClaim {
						t.Fatalf("path %s -> %s walked through unreadable CLAIM: %v", from, to, path)
					}
				}
			}
		}
	}

	noMaint := func(r RecordType) bool {
		return Permission(r) != "fleet.maintenance.view"
	}
	for _, r := range VisibleTypes(noMaint) {
		if r == RecordWorkOrder {
			t.Fatalf("WORK_ORDER leaked into VisibleTypes without fleet.maintenance.view")
		}
	}
	if _, ok := PathForViewer(RecordTruck, RecordWorkOrder, noMaint); ok {
		t.Fatal("expected no path to WORK_ORDER without fleet.maintenance.view")
	}

	noFiles := func(r RecordType) bool {
		return Permission(r) != "settings.files.view"
	}
	if _, ok := PathForViewer(RecordShipment, RecordFile, noFiles); ok {
		t.Fatal("expected no path to FILE without settings.files.view")
	}

	directPairs := [][2]RecordType{
		{RecordTruck, RecordWorkOrder},
		{RecordWorkOrder, RecordFile},
		{RecordShipment, RecordCase},
		{RecordCase, RecordClaim},
		{RecordOfficeUser, RecordTrip},
		{RecordOfficeUser, RecordDispatchTeam},
		{RecordDispatchTeam, RecordTruck},
		{RecordDriverStatement, RecordFuel},
		{RecordTruck, RecordFuel},
		{RecordDriverStatement, RecordToll},
		{RecordTruck, RecordToll},
		{RecordDriver, RecordComplianceDoc},
		{RecordTruck, RecordComplianceDoc},
	}
	for _, pair := range directPairs {
		path, ok := Path(pair[0], pair[1])
		if !ok || len(path) != 2 || path[0] != pair[0] || path[1] != pair[1] {
			t.Fatalf("expected direct edge %s -> %s, got %v (ok=%v)", pair[0], pair[1], path, ok)
		}
	}

	// Phase 3 fuel, tolls and compliance docs (DEV-4682).
	if p, ok := Path(RecordDriver, RecordFuel); !ok || len(p) != 3 || p[0] != RecordDriver || p[1] != RecordDriverStatement || p[2] != RecordFuel {
		t.Fatalf("expected DRIVER -> DRIVER_STATEMENT -> FUEL, got %v (ok=%v)", p, ok)
	}
	if p, ok := Path(RecordDriver, RecordToll); !ok || len(p) != 3 || p[0] != RecordDriver || p[1] != RecordDriverStatement || p[2] != RecordToll {
		t.Fatalf("expected DRIVER -> DRIVER_STATEMENT -> TOLL, got %v (ok=%v)", p, ok)
	}

	noFuel := func(r RecordType) bool {
		return Permission(r) != "accounting.relay_fuel.view"
	}
	for _, r := range VisibleTypes(noFuel) {
		if r == RecordFuel {
			t.Fatalf("FUEL leaked into VisibleTypes without accounting.relay_fuel.view")
		}
	}
	if _, ok := PathForViewer(RecordDriver, RecordFuel, noFuel); ok {
		t.Fatal("expected no path to FUEL without accounting.relay_fuel.view")
	}

	noCompliance := func(r RecordType) bool {
		return Permission(r) != "settings.compliance.view"
	}
	for _, r := range VisibleTypes(noCompliance) {
		if r == RecordComplianceDoc {
			t.Fatalf("COMPLIANCE_DOC leaked into VisibleTypes without settings.compliance.view")
		}
	}
	if _, ok := PathForViewer(RecordDriver, RecordComplianceDoc, noCompliance); ok {
		t.Fatal("expected no path to COMPLIANCE_DOC without settings.compliance.view")
	}

	// Phase 5 accounting and vendor types (DEV-6139).
	phase5AccountingDirect := [][2]RecordType{
		{RecordWorkOrder, RecordVendor},
		{RecordVendor, RecordVendorBill},
		{RecordWorkOrder, RecordVendorBill},
		{RecordCase, RecordVendorBill},
		{RecordTruck, RecordVendorBill},
		{RecordTrailer, RecordVendorBill},
		{RecordVendor, RecordExpense},
		{RecordTruck, RecordExpense},
		{RecordDriver, RecordExpense},
		{RecordTrip, RecordExpense},
		{RecordOfficeUser, RecordDispatcherStatement},
		{RecordDispatchTeam, RecordDispatcherStatement},
		{RecordDriver, RecordDriverBalance},
		{RecordDriverStatement, RecordDriverBalance},
		{RecordTruck, RecordAssetCharge},
		{RecordTrailer, RecordAssetCharge},
		{RecordDriver, RecordAssetCharge},
		{RecordOwner, RecordAssetCharge},
		{RecordOfficeUser, RecordAssetCharge},
		{RecordDriverStatement, RecordAssetCharge},
		{RecordOwnerStatement, RecordAssetCharge},
	}
	for _, pair := range phase5AccountingDirect {
		path, ok := Path(pair[0], pair[1])
		if !ok || len(path) != 2 || path[0] != pair[0] || path[1] != pair[1] {
			t.Fatalf("expected direct edge %s -> %s, got %v (ok=%v)", pair[0], pair[1], path, ok)
		}
	}

	// User without vendor_bills and expenses sees neither and never steps through them.
	noBillsOrExpenses := func(r RecordType) bool {
		return Permission(r) != "accounting.vendor_bills.view" && Permission(r) != "accounting.expenses.view"
	}
	for _, r := range VisibleTypes(noBillsOrExpenses) {
		if r == RecordVendorBill || r == RecordExpense {
			t.Fatalf("%s leaked into VisibleTypes without permission", r)
		}
	}
	for _, from := range AllRecordTypes {
		for _, to := range AllRecordTypes {
			if path, ok := PathForViewer(from, to, noBillsOrExpenses); ok {
				for _, step := range path {
					if step == RecordVendorBill || step == RecordExpense {
						t.Fatalf("path %s -> %s stepped through hidden %s: %v", from, to, step, path)
					}
				}
			}
		}
	}
	// WORK_ORDER <-> VENDOR links through vendor_bills and requires accounting.vendor_bills.view.
	// Without vendor_bills and expenses, Truck/Trailer/WorkOrder cannot reach Vendor at all.
	if EdgeReadable(RecordWorkOrder, RecordVendor, noBillsOrExpenses) {
		t.Fatal("expected WORK_ORDER -> VENDOR edge blocked without accounting.vendor_bills.view")
	}
	if EdgeReadable(RecordVendor, RecordWorkOrder, noBillsOrExpenses) {
		t.Fatal("expected VENDOR -> WORK_ORDER edge blocked without accounting.vendor_bills.view")
	}
	for _, pair := range [][2]RecordType{
		{RecordTruck, RecordVendor},
		{RecordVendor, RecordTruck},
		{RecordTrailer, RecordVendor},
		{RecordWorkOrder, RecordVendor},
		{RecordVendor, RecordWorkOrder},
	} {
		if p, ok := PathForViewer(pair[0], pair[1], noBillsOrExpenses); ok {
			t.Fatalf("expected no path %s -> %s when bills and expenses are hidden, got %v", pair[0], pair[1], p)
		}
	}
	// Without vendor_bills but WITH expenses, TRUCK -> VENDOR routes via EXPENSE, never WORK_ORDER.
	noBillsOnly := func(r RecordType) bool {
		return Permission(r) != "accounting.vendor_bills.view"
	}
	if p, ok := PathForViewer(RecordTruck, RecordVendor, noBillsOnly); !ok || len(p) != 3 || p[1] != RecordExpense {
		t.Fatalf("expected TRUCK -> EXPENSE -> VENDOR without vendor_bills.view, got %v (ok=%v)", p, ok)
	}
	if p, ok := PathForViewer(RecordWorkOrder, RecordVendor, noBillsOnly); ok && len(p) == 2 {
		t.Fatalf("expected direct WORK_ORDER -> VENDOR blocked without vendor_bills.view, got %v", p)
	}
}
