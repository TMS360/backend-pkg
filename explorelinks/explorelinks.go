// Package explorelinks is the shared, code-defined graph of links between
// Chassiq record types (DEV-4665).
//
// It sits next to fieldcatalog so Context Explorer (backend-load) and later
// Board Builder (backend-workspaces) share one source of truth for how record
// types connect, which service owns each hop, whether a hop is dated, and which
// permission gates each record type and hop.
//
// Like fieldcatalog, this package carries only the semantic contract (no SQL,
// no gRPC clients). Adding a new record type or link is a reviewed code change
// with a test.
package explorelinks

// RecordType is the uppercase record class vocabulary shared with fieldcatalog
// and Context Explorer's GraphQL enum.
type RecordType string

const (
	// RecordOwner is a truck owner (owner-operator or leasing company) in tms-loads.
	RecordOwner RecordType = "OWNER"
	// RecordTruck is a truck in tms-loads.
	RecordTruck RecordType = "TRUCK"
	// RecordTrailer is a trailer in tms-loads (DEV-4675).
	RecordTrailer RecordType = "TRAILER"
	// RecordDriver is a driver in tms-auth.
	RecordDriver RecordType = "DRIVER"
	// RecordTrip is a trip in tms-loads.
	RecordTrip RecordType = "TRIP"
	// RecordShipment is a shipment (load) in tms-loads (DEV-4675).
	RecordShipment RecordType = "SHIPMENT"
	// RecordCustomer is a customer/broker in tms-mediator (DEV-4675).
	RecordCustomer RecordType = "CUSTOMER"
	// RecordInvoice is a customer invoice in backend-accounting (DEV-4675).
	RecordInvoice RecordType = "INVOICE"
	// RecordEscrow is a driver's escrow balance account in backend-accounting (DEV-4681).
	RecordEscrow RecordType = "ESCROW"
	// RecordFailure is a failure report (incident task) in backend-tasks (DEV-4681).
	RecordFailure RecordType = "FAILURE"
	// RecordDriverStatement is a driver pay statement (ST-) in backend-accounting.
	RecordDriverStatement RecordType = "DRIVER_STATEMENT"
	// RecordOwnerStatement is a truck owner settlement (TO-) in backend-accounting.
	RecordOwnerStatement RecordType = "OWNER_STATEMENT"
	// RecordWorkOrder is a maintenance work order (WO-) in backend-tasks (DEV-6138).
	RecordWorkOrder RecordType = "WORK_ORDER"
	// RecordCase is a risk (RM-) or safety (SFT-) case in backend-tasks (DEV-6138).
	RecordCase RecordType = "CASE"
	// RecordClaim is an insurance claim (CLM-) in backend-tasks (DEV-6138).
	RecordClaim RecordType = "CLAIM"
	// RecordTask is an ordinary non-work-order task in backend-tasks (DEV-6138).
	RecordTask RecordType = "TASK"
	// RecordOfficeUser is an office user / dispatcher in tms-auth (DEV-6138).
	RecordOfficeUser RecordType = "OFFICE_USER"
	// RecordDispatchTeam is a dispatch team in tms-teams (DEV-6138).
	RecordDispatchTeam RecordType = "DISPATCH_TEAM"
	// RecordFile is a general linked file in tms-files (DEV-6138).
	RecordFile RecordType = "FILE"
	// RecordFuel is a fuel purchase transaction in backend-accounting (DEV-4682).
	RecordFuel RecordType = "FUEL"
	// RecordToll is a toll crossing in backend-accounting (DEV-4682).
	RecordToll RecordType = "TOLL"
	// RecordComplianceDoc is a compliance document in tms-files (DEV-4682).
	RecordComplianceDoc RecordType = "COMPLIANCE_DOC"
	// RecordVendor is an AP vendor / repair shop in backend-accounting (DEV-6139).
	RecordVendor RecordType = "VENDOR"
	// RecordVendorBill is a vendor / shop bill in backend-accounting (DEV-6139).
	RecordVendorBill RecordType = "VENDOR_BILL"
	// RecordExpense is a company expense in backend-accounting (DEV-6139).
	RecordExpense RecordType = "EXPENSE"
	// RecordDispatcherStatement is a dispatcher pay statement (DP-) in backend-accounting (DEV-6139).
	RecordDispatcherStatement RecordType = "DISPATCHER_STATEMENT"
	// RecordDriverBalance is a non-escrow driver balance account in backend-accounting (DEV-6139).
	RecordDriverBalance RecordType = "DRIVER_BALANCE"
	// RecordAssetCharge is an asset (truck/trailer) or person charge line in backend-accounting (DEV-6139).
	RecordAssetCharge RecordType = "ASSET_CHARGE"
)

// Owning service names matching searchcatalog.
const (
	ServiceLoads      = "tms-loads"
	ServiceTeams      = "tms-teams"
	ServiceAuth       = "tms-auth"
	ServiceMediator   = "tms-mediator"
	ServiceAccounting = "backend-accounting"
	ServiceTasks      = "backend-tasks"
	ServiceFiles      = "tms-files"
)

// Hop identifiers used by walkers to dispatch each link to its owning service.
const (
	HopOwnershipPeriods                 = "ownership_periods"
	HopCrewHistory                      = "crew_history"
	HopTrailerCrewHistoryByTruck        = "trailer_crew_history_by_truck"
	HopTrailerCrewHistoryByDriver       = "trailer_crew_history_by_driver"
	HopTripsByTruck                     = "trips_by_truck"
	HopTripsByDriver                    = "trips_by_driver"
	HopShipmentsByTrip                  = "shipments_by_trip"
	HopCustomersByShipment              = "customers_by_shipment"
	HopInvoicesByShipment               = "invoices_by_shipment"
	HopEscrowByDriver                   = "escrow_by_driver"
	HopFailuresByShipment               = "failures_by_shipment"
	HopFailuresByDriver                 = "failures_by_driver"
	HopFailuresByTruck                  = "failures_by_truck"
	HopDriverStatementsByTrip           = "driver_statements_by_trip"
	HopOwnerStatementsByTrip            = "owner_statements_by_trip"
	HopDriverStatementsByDriver         = "driver_statements_by_driver"
	HopOwnerStatementsByOwner           = "owner_statements_by_owner"
	HopWorkOrdersByTruck                = "work_orders_by_truck"
	HopWorkOrdersByTrailer              = "work_orders_by_trailer"
	HopCasesByShipment                  = "cases_by_shipment"
	HopCasesByDriver                    = "cases_by_driver"
	HopCasesByTruck                     = "cases_by_truck"
	HopCasesByTrailer                   = "cases_by_trailer"
	HopClaimsByShipment                 = "claims_by_shipment"
	HopClaimsByTrip                     = "claims_by_trip"
	HopClaimsByDriver                   = "claims_by_driver"
	HopClaimsByTruck                    = "claims_by_truck"
	HopClaimsByTrailer                  = "claims_by_trailer"
	HopClaimsByCase                     = "claims_by_case"
	HopTasksByShipment                  = "tasks_by_shipment"
	HopTasksByTrip                      = "tasks_by_trip"
	HopTasksByDriver                    = "tasks_by_driver"
	HopTasksByTruck                     = "tasks_by_truck"
	HopTasksByTrailer                   = "tasks_by_trailer"
	HopTasksByDispatchTeam              = "tasks_by_dispatch_team"
	HopTasksByOfficeUser                = "tasks_by_office_user"
	HopOfficeUsersByTrip                = "office_users_by_trip"
	HopTeamDispatchers                  = "team_dispatchers"
	HopTeamTruckRoster                  = "team_truck_roster"
	HopFilesByShipment                  = "files_by_shipment"
	HopFilesByTrip                      = "files_by_trip"
	HopFilesByDriver                    = "files_by_driver"
	HopFilesByTruck                     = "files_by_truck"
	HopFilesByTrailer                   = "files_by_trailer"
	HopFilesByTask                      = "files_by_task"
	HopFilesByWorkOrder                 = "files_by_work_order"
	HopFuelByDriverStatement            = "fuel_by_driver_statement"
	HopFuelByTruck                      = "fuel_by_truck"
	HopTollsByDriverStatement           = "tolls_by_driver_statement"
	HopTollsByTruck                     = "tolls_by_truck"
	HopComplianceDocsByDriver           = "compliance_docs_by_driver"
	HopComplianceDocsByTruck            = "compliance_docs_by_truck"
	HopVendorsByWorkOrder               = "vendors_by_work_order"
	HopVendorBillsByVendor              = "vendor_bills_by_vendor"
	HopVendorBillsByWorkOrder           = "vendor_bills_by_work_order"
	HopVendorBillsByCase                = "vendor_bills_by_case"
	HopVendorBillsByTruck               = "vendor_bills_by_truck"
	HopVendorBillsByTrailer             = "vendor_bills_by_trailer"
	HopExpensesByVendor                 = "expenses_by_vendor"
	HopExpensesByTruck                  = "expenses_by_truck"
	HopExpensesByDriver                 = "expenses_by_driver"
	HopExpensesByTrip                   = "expenses_by_trip"
	HopDispatcherStatementsByOfficeUser = "dispatcher_statements_by_office_user"
	HopDispatcherStatementsByTeam       = "dispatcher_statements_by_team"
	HopDriverBalancesByDriver           = "driver_balances_by_driver"
	HopDriverBalancesByStatement        = "driver_balances_by_statement"
	HopChargesByTruck                   = "charges_by_truck"
	HopChargesByTrailer                 = "charges_by_trailer"
	HopChargesByDriver                  = "charges_by_driver"
	HopChargesByOwner                   = "charges_by_owner"
	HopChargesByOfficeUser              = "charges_by_office_user"
	HopChargesByDriverStatement         = "charges_by_driver_statement"
	HopChargesByOwnerStatement          = "charges_by_owner_statement"
)

// AllRecordTypes lists every record type in canonical display order.
var AllRecordTypes = []RecordType{
	RecordOwner,
	RecordTruck,
	RecordTrailer,
	RecordDriver,
	RecordTrip,
	RecordShipment,
	RecordCustomer,
	RecordInvoice,
	RecordEscrow,
	RecordFailure,
	RecordDriverStatement,
	RecordOwnerStatement,
	RecordWorkOrder,
	RecordCase,
	RecordClaim,
	RecordTask,
	RecordOfficeUser,
	RecordDispatchTeam,
	RecordFile,
	RecordFuel,
	RecordToll,
	RecordComplianceDoc,
	RecordVendor,
	RecordVendorBill,
	RecordExpense,
	RecordDispatcherStatement,
	RecordDriverBalance,
	RecordAssetCharge,
}

// RecordMeta describes one record type: who owns its rows and which permission
// gates reading it.
type RecordMeta struct {
	Type       RecordType
	Service    string
	Permission string
}

// Records maps each RecordType to its owning service and view permission.
var Records = map[RecordType]RecordMeta{
	RecordOwner:               {Type: RecordOwner, Service: ServiceLoads, Permission: "fleet.trucks.view"},
	RecordTruck:               {Type: RecordTruck, Service: ServiceLoads, Permission: "fleet.trucks.view"},
	RecordTrailer:             {Type: RecordTrailer, Service: ServiceLoads, Permission: "fleet.trailers.view"},
	RecordDriver:              {Type: RecordDriver, Service: ServiceAuth, Permission: "drivers.drivers.view"},
	RecordTrip:                {Type: RecordTrip, Service: ServiceLoads, Permission: "shipments.trips.view"},
	RecordShipment:            {Type: RecordShipment, Service: ServiceLoads, Permission: "shipments.shipments.view"},
	RecordCustomer:            {Type: RecordCustomer, Service: ServiceMediator, Permission: "customers.brokers.view"},
	RecordInvoice:             {Type: RecordInvoice, Service: ServiceAccounting, Permission: "accounting.invoices.view"},
	RecordEscrow:              {Type: RecordEscrow, Service: ServiceAccounting, Permission: "drivers.balance.view"},
	RecordFailure:             {Type: RecordFailure, Service: ServiceTasks, Permission: "tasks.tasks.view"},
	RecordDriverStatement:     {Type: RecordDriverStatement, Service: ServiceAccounting, Permission: "accounting.pay_statements.view"},
	RecordOwnerStatement:      {Type: RecordOwnerStatement, Service: ServiceAccounting, Permission: "accounting.pay_statements.view"},
	RecordWorkOrder:           {Type: RecordWorkOrder, Service: ServiceTasks, Permission: "fleet.maintenance.view"},
	RecordCase:                {Type: RecordCase, Service: ServiceTasks, Permission: "tasks.tasks.view"},
	RecordClaim:               {Type: RecordClaim, Service: ServiceTasks, Permission: "claims_view"},
	RecordTask:                {Type: RecordTask, Service: ServiceTasks, Permission: "tasks.tasks.view"},
	RecordOfficeUser:          {Type: RecordOfficeUser, Service: ServiceAuth, Permission: "settings.office_users.view"},
	RecordDispatchTeam:        {Type: RecordDispatchTeam, Service: ServiceTeams, Permission: "teams.teams.view"},
	RecordFile:                {Type: RecordFile, Service: ServiceFiles, Permission: "settings.files.view"},
	RecordFuel:                {Type: RecordFuel, Service: ServiceAccounting, Permission: "accounting.relay_fuel.view"},
	RecordToll:                {Type: RecordToll, Service: ServiceAccounting, Permission: "accounting.pay_statements.view"},
	RecordComplianceDoc:       {Type: RecordComplianceDoc, Service: ServiceFiles, Permission: "settings.compliance.view"},
	RecordVendor:              {Type: RecordVendor, Service: ServiceAccounting, Permission: "accounting.vendors.view"},
	RecordVendorBill:          {Type: RecordVendorBill, Service: ServiceAccounting, Permission: "accounting.vendor_bills.view"},
	RecordExpense:             {Type: RecordExpense, Service: ServiceAccounting, Permission: "accounting.expenses.view"},
	RecordDispatcherStatement: {Type: RecordDispatcherStatement, Service: ServiceAccounting, Permission: "accounting.pay_statements.view"},
	RecordDriverBalance:       {Type: RecordDriverBalance, Service: ServiceAccounting, Permission: "drivers.balance.view"},
	RecordAssetCharge:         {Type: RecordAssetCharge, Service: ServiceAccounting, Permission: "fleet.asset_charges.view"},
}

// IsValid reports whether r is a declared record type.
func (r RecordType) IsValid() bool {
	_, ok := Records[r]
	return ok
}

// Permission returns the view permission required to read record type r.
func Permission(r RecordType) string {
	return Records[r].Permission
}

// Edge describes one undirected link between two record types (DEV-4665).
// Walkers may traverse an edge in either direction via FindEdge.
type Edge struct {
	From       RecordType
	To         RecordType
	Hop        string
	Service    string
	Dated      bool
	Permission string
	// Through names an intermediate record type whose backing table joins From
	// and To (for example WORK_ORDER <-> VENDOR joins through VENDOR_BILL). A
	// viewer must also be able to read Through to traverse this edge.
	Through RecordType
}

// Edges is the canonical list of links between record types.
var Edges = []Edge{
	{From: RecordOwner, To: RecordTruck, Hop: HopOwnershipPeriods, Service: ServiceLoads, Dated: true, Permission: "fleet.trucks.view"},
	{From: RecordTruck, To: RecordDriver, Hop: HopCrewHistory, Service: ServiceTeams, Dated: true, Permission: "drivers.drivers.view"},
	{From: RecordTruck, To: RecordTrailer, Hop: HopTrailerCrewHistoryByTruck, Service: ServiceTeams, Dated: true, Permission: "fleet.trailers.view"},
	{From: RecordDriver, To: RecordTrailer, Hop: HopTrailerCrewHistoryByDriver, Service: ServiceTeams, Dated: true, Permission: "fleet.trailers.view"},
	{From: RecordTruck, To: RecordTrip, Hop: HopTripsByTruck, Service: ServiceLoads, Dated: false, Permission: "shipments.trips.view"},
	{From: RecordDriver, To: RecordTrip, Hop: HopTripsByDriver, Service: ServiceLoads, Dated: false, Permission: "shipments.trips.view"},
	{From: RecordTrip, To: RecordShipment, Hop: HopShipmentsByTrip, Service: ServiceLoads, Dated: false, Permission: "shipments.shipments.view"},
	{From: RecordShipment, To: RecordCustomer, Hop: HopCustomersByShipment, Service: ServiceLoads, Dated: false, Permission: "customers.brokers.view"},
	{From: RecordShipment, To: RecordInvoice, Hop: HopInvoicesByShipment, Service: ServiceAccounting, Dated: false, Permission: "accounting.invoices.view"},
	{From: RecordDriver, To: RecordEscrow, Hop: HopEscrowByDriver, Service: ServiceAccounting, Dated: false, Permission: "drivers.balance.view"},
	{From: RecordShipment, To: RecordFailure, Hop: HopFailuresByShipment, Service: ServiceTasks, Dated: false, Permission: "tasks.tasks.view"},
	{From: RecordDriver, To: RecordFailure, Hop: HopFailuresByDriver, Service: ServiceTasks, Dated: false, Permission: "tasks.tasks.view"},
	{From: RecordTruck, To: RecordFailure, Hop: HopFailuresByTruck, Service: ServiceTasks, Dated: false, Permission: "tasks.tasks.view"},
	{From: RecordTrip, To: RecordDriverStatement, Hop: HopDriverStatementsByTrip, Service: ServiceAccounting, Dated: false, Permission: "accounting.pay_statements.view"},
	{From: RecordTrip, To: RecordOwnerStatement, Hop: HopOwnerStatementsByTrip, Service: ServiceAccounting, Dated: false, Permission: "accounting.pay_statements.view"},
	{From: RecordDriver, To: RecordDriverStatement, Hop: HopDriverStatementsByDriver, Service: ServiceAccounting, Dated: false, Permission: "accounting.pay_statements.view"},
	{From: RecordOwner, To: RecordOwnerStatement, Hop: HopOwnerStatementsByOwner, Service: ServiceAccounting, Dated: false, Permission: "accounting.pay_statements.view"},
	// Phase 5 operational and work types (DEV-6138).
	{From: RecordTruck, To: RecordWorkOrder, Hop: HopWorkOrdersByTruck, Service: ServiceTasks, Dated: false, Permission: "fleet.maintenance.view"},
	{From: RecordTrailer, To: RecordWorkOrder, Hop: HopWorkOrdersByTrailer, Service: ServiceTasks, Dated: false, Permission: "fleet.maintenance.view"},
	{From: RecordShipment, To: RecordCase, Hop: HopCasesByShipment, Service: ServiceTasks, Dated: false, Permission: "tasks.tasks.view"},
	{From: RecordDriver, To: RecordCase, Hop: HopCasesByDriver, Service: ServiceTasks, Dated: false, Permission: "tasks.tasks.view"},
	{From: RecordTruck, To: RecordCase, Hop: HopCasesByTruck, Service: ServiceTasks, Dated: false, Permission: "tasks.tasks.view"},
	{From: RecordTrailer, To: RecordCase, Hop: HopCasesByTrailer, Service: ServiceTasks, Dated: false, Permission: "tasks.tasks.view"},
	{From: RecordShipment, To: RecordClaim, Hop: HopClaimsByShipment, Service: ServiceTasks, Dated: false, Permission: "claims_view"},
	{From: RecordTrip, To: RecordClaim, Hop: HopClaimsByTrip, Service: ServiceTasks, Dated: false, Permission: "claims_view"},
	{From: RecordDriver, To: RecordClaim, Hop: HopClaimsByDriver, Service: ServiceTasks, Dated: false, Permission: "claims_view"},
	{From: RecordTruck, To: RecordClaim, Hop: HopClaimsByTruck, Service: ServiceTasks, Dated: false, Permission: "claims_view"},
	{From: RecordTrailer, To: RecordClaim, Hop: HopClaimsByTrailer, Service: ServiceTasks, Dated: false, Permission: "claims_view"},
	{From: RecordCase, To: RecordClaim, Hop: HopClaimsByCase, Service: ServiceTasks, Dated: false, Permission: "claims_view"},
	{From: RecordShipment, To: RecordTask, Hop: HopTasksByShipment, Service: ServiceTasks, Dated: false, Permission: "tasks.tasks.view"},
	{From: RecordTrip, To: RecordTask, Hop: HopTasksByTrip, Service: ServiceTasks, Dated: false, Permission: "tasks.tasks.view"},
	{From: RecordDriver, To: RecordTask, Hop: HopTasksByDriver, Service: ServiceTasks, Dated: false, Permission: "tasks.tasks.view"},
	{From: RecordTruck, To: RecordTask, Hop: HopTasksByTruck, Service: ServiceTasks, Dated: false, Permission: "tasks.tasks.view"},
	{From: RecordTrailer, To: RecordTask, Hop: HopTasksByTrailer, Service: ServiceTasks, Dated: false, Permission: "tasks.tasks.view"},
	{From: RecordDispatchTeam, To: RecordTask, Hop: HopTasksByDispatchTeam, Service: ServiceTasks, Dated: false, Permission: "tasks.tasks.view"},
	{From: RecordOfficeUser, To: RecordTask, Hop: HopTasksByOfficeUser, Service: ServiceTasks, Dated: false, Permission: "tasks.tasks.view"},
	{From: RecordTrip, To: RecordOfficeUser, Hop: HopOfficeUsersByTrip, Service: ServiceLoads, Dated: false, Permission: "settings.office_users.view"},
	{From: RecordDispatchTeam, To: RecordOfficeUser, Hop: HopTeamDispatchers, Service: ServiceTeams, Dated: true, Permission: "settings.office_users.view"},
	{From: RecordTruck, To: RecordDispatchTeam, Hop: HopTeamTruckRoster, Service: ServiceTeams, Dated: true, Permission: "teams.teams.view"},
	{From: RecordShipment, To: RecordFile, Hop: HopFilesByShipment, Service: ServiceFiles, Dated: false, Permission: "settings.files.view"},
	{From: RecordTrip, To: RecordFile, Hop: HopFilesByTrip, Service: ServiceFiles, Dated: false, Permission: "settings.files.view"},
	{From: RecordDriver, To: RecordFile, Hop: HopFilesByDriver, Service: ServiceFiles, Dated: false, Permission: "settings.files.view"},
	{From: RecordTruck, To: RecordFile, Hop: HopFilesByTruck, Service: ServiceFiles, Dated: false, Permission: "settings.files.view"},
	{From: RecordTrailer, To: RecordFile, Hop: HopFilesByTrailer, Service: ServiceFiles, Dated: false, Permission: "settings.files.view"},
	{From: RecordTask, To: RecordFile, Hop: HopFilesByTask, Service: ServiceFiles, Dated: false, Permission: "settings.files.view"},
	{From: RecordWorkOrder, To: RecordFile, Hop: HopFilesByWorkOrder, Service: ServiceFiles, Dated: false, Permission: "settings.files.view"},
	{From: RecordDriverStatement, To: RecordFuel, Hop: HopFuelByDriverStatement, Service: ServiceAccounting, Dated: false, Permission: "accounting.relay_fuel.view"},
	{From: RecordTruck, To: RecordFuel, Hop: HopFuelByTruck, Service: ServiceAccounting, Dated: false, Permission: "accounting.relay_fuel.view"},
	{From: RecordDriverStatement, To: RecordToll, Hop: HopTollsByDriverStatement, Service: ServiceAccounting, Dated: false, Permission: "accounting.pay_statements.view"},
	{From: RecordTruck, To: RecordToll, Hop: HopTollsByTruck, Service: ServiceAccounting, Dated: false, Permission: "accounting.pay_statements.view"},
	{From: RecordDriver, To: RecordComplianceDoc, Hop: HopComplianceDocsByDriver, Service: ServiceFiles, Dated: false, Permission: "settings.compliance.view"},
	{From: RecordTruck, To: RecordComplianceDoc, Hop: HopComplianceDocsByTruck, Service: ServiceFiles, Dated: false, Permission: "settings.compliance.view"},
	// Phase 5 accounting and vendor types (DEV-6139).
	{From: RecordWorkOrder, To: RecordVendor, Hop: HopVendorsByWorkOrder, Service: ServiceAccounting, Dated: false, Permission: "accounting.vendors.view", Through: RecordVendorBill},
	{From: RecordVendor, To: RecordVendorBill, Hop: HopVendorBillsByVendor, Service: ServiceAccounting, Dated: false, Permission: "accounting.vendor_bills.view"},
	{From: RecordWorkOrder, To: RecordVendorBill, Hop: HopVendorBillsByWorkOrder, Service: ServiceAccounting, Dated: false, Permission: "accounting.vendor_bills.view"},
	{From: RecordCase, To: RecordVendorBill, Hop: HopVendorBillsByCase, Service: ServiceAccounting, Dated: false, Permission: "accounting.vendor_bills.view"},
	{From: RecordTruck, To: RecordVendorBill, Hop: HopVendorBillsByTruck, Service: ServiceAccounting, Dated: false, Permission: "accounting.vendor_bills.view"},
	{From: RecordTrailer, To: RecordVendorBill, Hop: HopVendorBillsByTrailer, Service: ServiceAccounting, Dated: false, Permission: "accounting.vendor_bills.view"},
	{From: RecordVendor, To: RecordExpense, Hop: HopExpensesByVendor, Service: ServiceAccounting, Dated: false, Permission: "accounting.expenses.view"},
	{From: RecordTruck, To: RecordExpense, Hop: HopExpensesByTruck, Service: ServiceAccounting, Dated: false, Permission: "accounting.expenses.view"},
	{From: RecordDriver, To: RecordExpense, Hop: HopExpensesByDriver, Service: ServiceAccounting, Dated: false, Permission: "accounting.expenses.view"},
	{From: RecordTrip, To: RecordExpense, Hop: HopExpensesByTrip, Service: ServiceAccounting, Dated: false, Permission: "accounting.expenses.view"},
	{From: RecordOfficeUser, To: RecordDispatcherStatement, Hop: HopDispatcherStatementsByOfficeUser, Service: ServiceAccounting, Dated: false, Permission: "accounting.pay_statements.view"},
	{From: RecordDispatchTeam, To: RecordDispatcherStatement, Hop: HopDispatcherStatementsByTeam, Service: ServiceAccounting, Dated: false, Permission: "accounting.pay_statements.view"},
	{From: RecordDriver, To: RecordDriverBalance, Hop: HopDriverBalancesByDriver, Service: ServiceAccounting, Dated: false, Permission: "drivers.balance.view"},
	{From: RecordDriverStatement, To: RecordDriverBalance, Hop: HopDriverBalancesByStatement, Service: ServiceAccounting, Dated: false, Permission: "drivers.balance.view"},
	{From: RecordTruck, To: RecordAssetCharge, Hop: HopChargesByTruck, Service: ServiceAccounting, Dated: false, Permission: "fleet.asset_charges.view"},
	{From: RecordTrailer, To: RecordAssetCharge, Hop: HopChargesByTrailer, Service: ServiceAccounting, Dated: false, Permission: "fleet.asset_charges.view"},
	{From: RecordDriver, To: RecordAssetCharge, Hop: HopChargesByDriver, Service: ServiceAccounting, Dated: false, Permission: "fleet.asset_charges.view"},
	{From: RecordOwner, To: RecordAssetCharge, Hop: HopChargesByOwner, Service: ServiceAccounting, Dated: false, Permission: "fleet.asset_charges.view"},
	{From: RecordOfficeUser, To: RecordAssetCharge, Hop: HopChargesByOfficeUser, Service: ServiceAccounting, Dated: false, Permission: "fleet.asset_charges.view"},
	{From: RecordDriverStatement, To: RecordAssetCharge, Hop: HopChargesByDriverStatement, Service: ServiceAccounting, Dated: false, Permission: "fleet.asset_charges.view"},
	{From: RecordOwnerStatement, To: RecordAssetCharge, Hop: HopChargesByOwnerStatement, Service: ServiceAccounting, Dated: false, Permission: "fleet.asset_charges.view"},
}

// Paths holds the fixed walk path for every ordered pair of distinct record
// types. Statement paths from cross-entity chips walk through TRIP so per-trip
// intersection can be enforced cleanly.
var Paths = map[[2]RecordType][]RecordType{
	// From OWNER
	{RecordOwner, RecordTruck}:           {RecordOwner, RecordTruck},
	{RecordOwner, RecordDriver}:          {RecordOwner, RecordTruck, RecordDriver},
	{RecordOwner, RecordTrip}:            {RecordOwner, RecordTruck, RecordTrip},
	{RecordOwner, RecordOwnerStatement}:  {RecordOwner, RecordOwnerStatement},
	{RecordOwner, RecordDriverStatement}: {RecordOwner, RecordTruck, RecordTrip, RecordDriverStatement},

	// From TRUCK
	{RecordTruck, RecordOwner}:           {RecordTruck, RecordOwner},
	{RecordTruck, RecordDriver}:          {RecordTruck, RecordDriver},
	{RecordTruck, RecordTrip}:            {RecordTruck, RecordTrip},
	{RecordTruck, RecordDriverStatement}: {RecordTruck, RecordTrip, RecordDriverStatement},
	{RecordTruck, RecordOwnerStatement}:  {RecordTruck, RecordTrip, RecordOwnerStatement},

	// From DRIVER
	{RecordDriver, RecordTruck}:           {RecordDriver, RecordTruck},
	{RecordDriver, RecordOwner}:           {RecordDriver, RecordTruck, RecordOwner},
	{RecordDriver, RecordTrip}:            {RecordDriver, RecordTrip},
	{RecordDriver, RecordDriverStatement}: {RecordDriver, RecordDriverStatement},
	{RecordDriver, RecordOwnerStatement}:  {RecordDriver, RecordTrip, RecordOwnerStatement},
	{RecordDriver, RecordFuel}:            {RecordDriver, RecordDriverStatement, RecordFuel},
	{RecordDriver, RecordToll}:            {RecordDriver, RecordDriverStatement, RecordToll},

	// From FUEL / TOLL to DRIVER (prefer driver statement when readable, DEV-4682)
	{RecordFuel, RecordDriver}: {RecordFuel, RecordDriverStatement, RecordDriver},
	{RecordToll, RecordDriver}: {RecordToll, RecordDriverStatement, RecordDriver},

	// From TRIP
	{RecordTrip, RecordTruck}:           {RecordTrip, RecordTruck},
	{RecordTrip, RecordOwner}:           {RecordTrip, RecordTruck, RecordOwner},
	{RecordTrip, RecordDriver}:          {RecordTrip, RecordDriver},
	{RecordTrip, RecordDriverStatement}: {RecordTrip, RecordDriverStatement},
	{RecordTrip, RecordOwnerStatement}:  {RecordTrip, RecordOwnerStatement},

	// From DRIVER_STATEMENT
	{RecordDriverStatement, RecordDriver}:         {RecordDriverStatement, RecordDriver},
	{RecordDriverStatement, RecordTrip}:           {RecordDriverStatement, RecordTrip},
	{RecordDriverStatement, RecordTruck}:          {RecordDriverStatement, RecordTrip, RecordTruck},
	{RecordDriverStatement, RecordOwner}:          {RecordDriverStatement, RecordTrip, RecordTruck, RecordOwner},
	{RecordDriverStatement, RecordOwnerStatement}: {RecordDriverStatement, RecordTrip, RecordOwnerStatement},

	// From OWNER_STATEMENT
	{RecordOwnerStatement, RecordOwner}:           {RecordOwnerStatement, RecordOwner},
	{RecordOwnerStatement, RecordTrip}:            {RecordOwnerStatement, RecordTrip},
	{RecordOwnerStatement, RecordTruck}:           {RecordOwnerStatement, RecordTrip, RecordTruck},
	{RecordOwnerStatement, RecordDriver}:          {RecordOwnerStatement, RecordTrip, RecordDriver},
	{RecordOwnerStatement, RecordDriverStatement}: {RecordOwnerStatement, RecordTrip, RecordDriverStatement},
}

// FindEdge returns the link between from and to oriented from -> to.
// When traversed in reverse of the canonical Edges entry, From and To are
// swapped and Permission reflects the target type's view permission.
func FindEdge(from, to RecordType) (Edge, bool) {
	for _, e := range Edges {
		if e.From == from && e.To == to {
			return e, true
		}
		if e.From == to && e.To == from {
			return Edge{
				From:       from,
				To:         to,
				Hop:        e.Hop,
				Service:    e.Service,
				Dated:      e.Dated,
				Permission: Permission(to),
				Through:    e.Through,
			}, true
		}
	}
	return Edge{}, false
}

// Path returns a copy of the fixed path from `from` to `to`, falling back to
// deterministic shortest BFS over Edges for pairs not explicitly pinned in Paths.
// When from == to, it returns a single-element slice [from].
func Path(from, to RecordType) ([]RecordType, bool) {
	if !from.IsValid() || !to.IsValid() {
		return nil, false
	}
	if from == to {
		return []RecordType{from}, true
	}
	if p, ok := Paths[[2]RecordType{from, to}]; ok {
		out := make([]RecordType, len(p))
		copy(out, p)
		return out, true
	}
	return bfsReadablePath(from, to, func(RecordType) bool { return true })
}

// PathForViewer returns a path from `from` to `to` using only record types the
// viewer may read. If the fixed path is fully readable it is returned directly;
// otherwise BFS finds the shortest readable path, never stepping through an
// unreadable type.
func PathForViewer(from, to RecordType, canRead func(RecordType) bool) ([]RecordType, bool) {
	if !from.IsValid() || !to.IsValid() || canRead == nil {
		return nil, false
	}
	if !canRead(from) || !canRead(to) {
		return nil, false
	}
	if from == to {
		return []RecordType{from}, true
	}
	if fixed, ok := Path(from, to); ok && allReadable(fixed, canRead) {
		return fixed, true
	}
	return bfsReadablePath(from, to, canRead)
}

// EdgeReadable reports whether a viewer with canRead may traverse the direct
// edge between from and to. Both endpoints and any Through intermediate type
// must be readable.
func EdgeReadable(from, to RecordType, canRead func(RecordType) bool) bool {
	if canRead == nil {
		return false
	}
	e, ok := FindEdge(from, to)
	if !ok {
		return false
	}
	if !canRead(from) || !canRead(to) {
		return false
	}
	if e.Through != "" && !canRead(e.Through) {
		return false
	}
	return true
}

func allReadable(path []RecordType, canRead func(RecordType) bool) bool {
	for i, r := range path {
		if !canRead(r) {
			return false
		}
		if i > 0 && !EdgeReadable(path[i-1], r, canRead) {
			return false
		}
	}
	return true
}

func bfsReadablePath(from, to RecordType, canRead func(RecordType) bool) ([]RecordType, bool) {
	visited := map[RecordType]bool{from: true}
	queue := [][]RecordType{{from}}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		last := cur[len(cur)-1]
		for _, next := range neighbors(last) {
			if visited[next] || !EdgeReadable(last, next, canRead) {
				continue
			}
			nextPath := make([]RecordType, len(cur)+1)
			copy(nextPath, cur)
			nextPath[len(cur)] = next
			if next == to {
				return nextPath, true
			}
			visited[next] = true
			queue = append(queue, nextPath)
		}
	}
	return nil, false
}

func neighbors(r RecordType) []RecordType {
	var out []RecordType
	for _, e := range Edges {
		if e.From == r {
			out = append(out, e.To)
		} else if e.To == r {
			out = append(out, e.From)
		}
	}
	return out
}

// VisibleTypes returns all record types in canonical order that pass canRead.
func VisibleTypes(canRead func(RecordType) bool) []RecordType {
	if canRead == nil {
		return nil
	}
	out := make([]RecordType, 0, len(AllRecordTypes))
	for _, r := range AllRecordTypes {
		if canRead(r) {
			out = append(out, r)
		}
	}
	return out
}
