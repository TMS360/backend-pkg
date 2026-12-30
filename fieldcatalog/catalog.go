package fieldcatalog

// Catalog is the first version of the shared field whitelist. Every entry was
// verified against the owning service's live GraphQL schema on 2026-08-03 — a
// requirements list is never transcribed on trust (DEV-1360). Paths, value
// types and permissions were confirmed in the owning schemas; the permission is
// the query-level @hasPerm that gates the owning read.
//
// Adding a field here is a reviewed code change with a test. There is no runtime
// path that adds a bindable field.
//
// Record types are grouped by owning service. TRUCK/TRAILER/TRIP are served by
// tms-loads, a proven board-data federation hop, and are bindable today.
// DRIVER_CREW is owned by tms-teams, which is NOT a board-data hop yet, so its
// (verified) fields are catalogued with Held=true — reachable by the reporting
// engine but withheld from board columns until the hop is proven (see the Held
// doc on Entry). Compliance status is a verified tms-files enum (CrewStatus-style
// STATUS value) but has no bindable record.field path on any covered record type
// today, so it is intentionally NOT invented here — it will be added when a
// concrete owning field (e.g. an asset's complianceStatus) is exposed.
var Catalog = []Entry{
	// === TRUCK — tms-loads getTrucks, gated fleet.trucks.view ===
	{RecordType: "TRUCK", Path: "truck.id", Label: "ID", ValueType: ValueID, Permission: "fleet.trucks.view"},
	{RecordType: "TRUCK", Path: "truck.number", Label: "Truck #", ValueType: ValueString, Permission: "fleet.trucks.view", Sortable: true},
	{RecordType: "TRUCK", Path: "truck.primaryDriverName", Label: "Primary driver", ValueType: ValueString, Permission: "fleet.trucks.view"},
	{RecordType: "TRUCK", Path: "truck.createdAt", Label: "Created", ValueType: ValueDate, Permission: "fleet.trucks.view", Sortable: true},

	// === TRAILER — tms-loads getTrailers, gated fleet.trailers.view ===
	{RecordType: "TRAILER", Path: "trailer.number", Label: "Trailer #", ValueType: ValueString, Permission: "fleet.trailers.view", Sortable: true},
	{RecordType: "TRAILER", Path: "trailer.primaryDriverName", Label: "Primary driver", ValueType: ValueString, Permission: "fleet.trailers.view"},
	{RecordType: "TRAILER", Path: "trailer.isCompanyTrailer", Label: "Company trailer", ValueType: ValueBool, Permission: "fleet.trailers.view"},
	{RecordType: "TRAILER", Path: "trailer.status", Label: "Status", ValueType: ValueStatus, Permission: "fleet.trailers.view", Sortable: true},

	// === TRIP — tms-loads getTrips, gated shipments.trips.view ===
	// trip.grossRate is editable in tms-loads via updateTripMiles (gated by the
	// separate trip-financials write permission); left read-only here (no
	// WriteBackKey) until the write-back iteration models a write permission.
	{RecordType: "TRIP", Path: "trip.tripNumber", Label: "Trip #", ValueType: ValueString, Permission: "shipments.trips.view", Sortable: true},
	{RecordType: "TRIP", Path: "trip.status", Label: "Status", ValueType: ValueStatus, Permission: "shipments.trips.view", Sortable: true},
	{RecordType: "TRIP", Path: "trip.loadedMiles", Label: "Loaded miles", ValueType: ValueNumber, Permission: "shipments.trips.view"},
	{RecordType: "TRIP", Path: "trip.emptyMiles", Label: "Empty miles", ValueType: ValueNumber, Permission: "shipments.trips.view", Sortable: true},
	{RecordType: "TRIP", Path: "trip.grossRate", Label: "Gross rate", ValueType: ValueNumber, Permission: "shipments.trips.view"},

	// === SHIPMENT — tms-loads getShipments, gated shipments.shipments.view (DEV-4675, DEV-4681) ===
	{RecordType: "SHIPMENT", Path: "shipment.loadNumber", Label: "Load #", ValueType: ValueString, Permission: "shipments.shipments.view", Sortable: true},
	{RecordType: "SHIPMENT", Path: "shipment.status", Label: "Status", ValueType: ValueStatus, Permission: "shipments.shipments.view", Sortable: true},
	{RecordType: "SHIPMENT", Path: "shipment.totalPay", Label: "Total pay", ValueType: ValueNumber, Permission: "shipments.shipments.view", Sortable: true},
	{RecordType: "SHIPMENT", Path: "shipment.createdAt", Label: "Created", ValueType: ValueDate, Permission: "shipments.shipments.view", Sortable: true},
	{RecordType: "SHIPMENT", Path: "shipment.hasFailure", Label: "Has failure", ValueType: ValueBool, Permission: "tasks.tasks.view"},
	{RecordType: "SHIPMENT", Path: "shipment.tonuStatus", Label: "TONU status", ValueType: ValueStatus, Permission: "tasks.tasks.view"},
	{RecordType: "SHIPMENT", Path: "shipment.pendingRRC", Label: "Pending RRC", ValueType: ValueBool, Permission: "shipments.shipments.view"},
	{RecordType: "SHIPMENT", Path: "shipment.noInvoice", Label: "No invoice", ValueType: ValueBool, Permission: "accounting.invoices.view"},
	{RecordType: "SHIPMENT", Path: "shipment.invoiceOverdue", Label: "Invoice overdue", ValueType: ValueBool, Permission: "accounting.invoices.view"},

	// === DRIVER — tms-auth drivers, escrow set filters gated drivers.balance.view (DEV-4681) ===
	{RecordType: "DRIVER", Path: "driver.hasEscrow", Label: "Has escrow", ValueType: ValueBool, Permission: "drivers.balance.view"},
	{RecordType: "DRIVER", Path: "driver.escrowMissedLastPayWeeks", Label: "No escrow paid (last pay weeks)", ValueType: ValueNumber, Permission: "drivers.balance.view"},

	// === CUSTOMER — tms-mediator customers, gated customers.brokers.view (DEV-4675) ===
	{RecordType: "CUSTOMER", Path: "customer.companyName", Label: "Customer", ValueType: ValueString, Permission: "customers.brokers.view", Sortable: true},
	{RecordType: "CUSTOMER", Path: "customer.status", Label: "Status", ValueType: ValueStatus, Permission: "customers.brokers.view", Sortable: true},
	{RecordType: "CUSTOMER", Path: "customer.mcNumber", Label: "MC #", ValueType: ValueString, Permission: "customers.brokers.view"},

	// === INVOICE — backend-accounting invoices, gated accounting.invoices.view (DEV-4675) ===
	{RecordType: "INVOICE", Path: "invoice.invoiceNumber", Label: "Invoice #", ValueType: ValueString, Permission: "accounting.invoices.view", Sortable: true},
	{RecordType: "INVOICE", Path: "invoice.status", Label: "Status", ValueType: ValueStatus, Permission: "accounting.invoices.view", Sortable: true},
	{RecordType: "INVOICE", Path: "invoice.paymentSubstate", Label: "Payment state", ValueType: ValueStatus, Permission: "accounting.invoices.view"},
	{RecordType: "INVOICE", Path: "invoice.total", Label: "Total", ValueType: ValueNumber, Permission: "accounting.invoices.view", Sortable: true},
	{RecordType: "INVOICE", Path: "invoice.dueDate", Label: "Due date", ValueType: ValueDate, Permission: "accounting.invoices.view", Sortable: true},

	// === ESCROW — backend-accounting driver escrow accounts, gated drivers.balance.view (DEV-4681) ===
	{RecordType: "ESCROW", Path: "escrow.open", Label: "Open", ValueType: ValueBool, Permission: "drivers.balance.view"},
	{RecordType: "ESCROW", Path: "escrow.belowTarget", Label: "Below target", ValueType: ValueBool, Permission: "drivers.balance.view"},
	{RecordType: "ESCROW", Path: "escrow.movedInPeriod", Label: "Money moved in period", ValueType: ValueBool, Permission: "drivers.balance.view"},
	{RecordType: "ESCROW", Path: "escrow.status", Label: "Status", ValueType: ValueStatus, Permission: "drivers.balance.view", Sortable: true},
	{RecordType: "ESCROW", Path: "escrow.held", Label: "Held", ValueType: ValueNumber, Permission: "drivers.balance.view", Sortable: true},
	{RecordType: "ESCROW", Path: "escrow.target", Label: "Target", ValueType: ValueNumber, Permission: "drivers.balance.view", Sortable: true},

	// === FAILURE — backend-tasks failure reports, gated tasks.tasks.view (DEV-4681) ===
	{RecordType: "FAILURE", Path: "failure.failureType", Label: "Failure type", ValueType: ValueString, Permission: "tasks.tasks.view", Sortable: true},
	{RecordType: "FAILURE", Path: "failure.topic", Label: "Topic", ValueType: ValueStatus, Permission: "tasks.tasks.view", Sortable: true},
	{RecordType: "FAILURE", Path: "failure.tonuStatus", Label: "TONU status", ValueType: ValueStatus, Permission: "tasks.tasks.view", Sortable: true},
	{RecordType: "FAILURE", Path: "failure.tonuAmount", Label: "TONU amount", ValueType: ValueNumber, Permission: "tasks.tasks.view", Sortable: true},
	{RecordType: "FAILURE", Path: "failure.createdAt", Label: "Date", ValueType: ValueDate, Permission: "tasks.tasks.view", Sortable: true},

	// === WORK_ORDER — backend-tasks maintenance work orders, gated fleet.maintenance.view (DEV-6138) ===
	{RecordType: "WORK_ORDER", Path: "workOrder.number", Label: "Work order #", ValueType: ValueString, Permission: "fleet.maintenance.view", Sortable: true},
	{RecordType: "WORK_ORDER", Path: "workOrder.kind", Label: "Kind", ValueType: ValueStatus, Permission: "fleet.maintenance.view", Sortable: true},
	{RecordType: "WORK_ORDER", Path: "workOrder.status", Label: "Status", ValueType: ValueStatus, Permission: "fleet.maintenance.view", Sortable: true},
	{RecordType: "WORK_ORDER", Path: "workOrder.fault", Label: "Fault", ValueType: ValueStatus, Permission: "fleet.maintenance.view", Sortable: true},
	{RecordType: "WORK_ORDER", Path: "workOrder.outOfService", Label: "Out of service", ValueType: ValueBool, Permission: "fleet.maintenance.view"},

	// === CASE — backend-tasks risk (RM-) and safety (SFT-) cases, gated tasks.tasks.view (DEV-6138) ===
	{RecordType: "CASE", Path: "case.number", Label: "Case #", ValueType: ValueString, Permission: "tasks.tasks.view", Sortable: true},
	{RecordType: "CASE", Path: "case.stage", Label: "Stage", ValueType: ValueStatus, Permission: "tasks.tasks.view", Sortable: true},
	{RecordType: "CASE", Path: "case.status", Label: "Status", ValueType: ValueStatus, Permission: "tasks.tasks.view", Sortable: true},

	// === CLAIM — backend-tasks insurance claims (CLM-), gated claims_view (DEV-6138) ===
	{RecordType: "CLAIM", Path: "claim.number", Label: "Claim #", ValueType: ValueString, Permission: "claims_view", Sortable: true},
	{RecordType: "CLAIM", Path: "claim.coverage", Label: "Coverage", ValueType: ValueStatus, Permission: "claims_view", Sortable: true},
	{RecordType: "CLAIM", Path: "claim.status", Label: "Status", ValueType: ValueStatus, Permission: "claims_view", Sortable: true},

	// === TASK — backend-tasks ordinary non-work-order tasks, gated tasks.tasks.view (DEV-6138) ===
	{RecordType: "TASK", Path: "task.status", Label: "Status", ValueType: ValueStatus, Permission: "tasks.tasks.view", Sortable: true},
	{RecordType: "TASK", Path: "task.priority", Label: "Priority", ValueType: ValueStatus, Permission: "tasks.tasks.view", Sortable: true},
	{RecordType: "TASK", Path: "task.dueDate", Label: "Due date", ValueType: ValueDate, Permission: "tasks.tasks.view", Sortable: true},

	// === OFFICE_USER — tms-auth office users / dispatchers, gated settings.office_users.view (DEV-6138) ===
	{RecordType: "OFFICE_USER", Path: "officeUser.name", Label: "Name", ValueType: ValueString, Permission: "settings.office_users.view", Sortable: true},
	{RecordType: "OFFICE_USER", Path: "officeUser.status", Label: "Status", ValueType: ValueStatus, Permission: "settings.office_users.view", Sortable: true},

	// === DISPATCH_TEAM — tms-teams dispatch teams, gated teams.teams.view (DEV-6138) ===
	{RecordType: "DISPATCH_TEAM", Path: "dispatchTeam.name", Label: "Team", ValueType: ValueString, Permission: "teams.teams.view", Sortable: true},

	// === FILE — tms-files general linked documents, gated settings.files.view (DEV-6138) ===
	{RecordType: "FILE", Path: "file.documentType", Label: "Document type", ValueType: ValueString, Permission: "settings.files.view", Sortable: true},
	{RecordType: "FILE", Path: "file.createdAt", Label: "Uploaded", ValueType: ValueDate, Permission: "settings.files.view", Sortable: true},

	// === FUEL — backend-accounting fuel purchases, gated accounting.relay_fuel.view (DEV-4682) ===
	{RecordType: "FUEL", Path: "fuel.merchantName", Label: "Merchant", ValueType: ValueString, Permission: "accounting.relay_fuel.view", Sortable: true},
	{RecordType: "FUEL", Path: "fuel.provider", Label: "Provider", ValueType: ValueStatus, Permission: "accounting.relay_fuel.view", Sortable: true},
	{RecordType: "FUEL", Path: "fuel.ingestStatus", Label: "Status", ValueType: ValueStatus, Permission: "accounting.relay_fuel.view", Sortable: true},
	{RecordType: "FUEL", Path: "fuel.amountPaid", Label: "Amount paid", ValueType: ValueNumber, Permission: "accounting.relay_fuel.view", Sortable: true},
	{RecordType: "FUEL", Path: "fuel.purchaseAt", Label: "Purchase date", ValueType: ValueDate, Permission: "accounting.relay_fuel.view", Sortable: true},

	// === TOLL — backend-accounting toll crossings, gated accounting.pay_statements.view (DEV-4682) ===
	{RecordType: "TOLL", Path: "toll.agency", Label: "Agency", ValueType: ValueString, Permission: "accounting.pay_statements.view", Sortable: true},
	{RecordType: "TOLL", Path: "toll.exitPlaza", Label: "Exit plaza", ValueType: ValueString, Permission: "accounting.pay_statements.view", Sortable: true},
	{RecordType: "TOLL", Path: "toll.matchStatus", Label: "Match status", ValueType: ValueStatus, Permission: "accounting.pay_statements.view", Sortable: true},
	{RecordType: "TOLL", Path: "toll.amount", Label: "Amount", ValueType: ValueNumber, Permission: "accounting.pay_statements.view", Sortable: true},
	{RecordType: "TOLL", Path: "toll.crossingDate", Label: "Crossing date", ValueType: ValueDate, Permission: "accounting.pay_statements.view", Sortable: true},

	// === COMPLIANCE_DOC — tms-files compliance documents, gated settings.compliance.view (DEV-4682) ===
	{RecordType: "COMPLIANCE_DOC", Path: "complianceDoc.documentType", Label: "Document type", ValueType: ValueString, Permission: "settings.compliance.view", Sortable: true},
	{RecordType: "COMPLIANCE_DOC", Path: "complianceDoc.status", Label: "Status", ValueType: ValueStatus, Permission: "settings.compliance.view", Sortable: true},
	{RecordType: "COMPLIANCE_DOC", Path: "complianceDoc.entityType", Label: "Entity type", ValueType: ValueStatus, Permission: "settings.compliance.view", Sortable: true},
	{RecordType: "COMPLIANCE_DOC", Path: "complianceDoc.expiresAt", Label: "Expiry date", ValueType: ValueDate, Permission: "settings.compliance.view", Sortable: true},

	// === VENDOR — backend-accounting AP vendors, gated accounting.vendors.view (DEV-6139) ===
	{RecordType: "VENDOR", Path: "vendor.name", Label: "Vendor", ValueType: ValueString, Permission: "accounting.vendors.view", Sortable: true},
	{RecordType: "VENDOR", Path: "vendor.type", Label: "Type", ValueType: ValueStatus, Permission: "accounting.vendors.view", Sortable: true},
	{RecordType: "VENDOR", Path: "vendor.status", Label: "Status", ValueType: ValueStatus, Permission: "accounting.vendors.view", Sortable: true},

	// === VENDOR_BILL — backend-accounting AP vendor bills, gated accounting.vendor_bills.view (DEV-6139) ===
	{RecordType: "VENDOR_BILL", Path: "vendorBill.billNumber", Label: "Bill #", ValueType: ValueString, Permission: "accounting.vendor_bills.view", Sortable: true},
	{RecordType: "VENDOR_BILL", Path: "vendorBill.status", Label: "Status", ValueType: ValueStatus, Permission: "accounting.vendor_bills.view", Sortable: true},
	{RecordType: "VENDOR_BILL", Path: "vendorBill.dueDate", Label: "Due date", ValueType: ValueDate, Permission: "accounting.vendor_bills.view", Sortable: true},
	{RecordType: "VENDOR_BILL", Path: "vendorBill.total", Label: "Total", ValueType: ValueNumber, Permission: "accounting.vendor_bills.view", Sortable: true},

	// === EXPENSE — backend-accounting company expenses, gated accounting.expenses.view (DEV-6139) ===
	{RecordType: "EXPENSE", Path: "expense.number", Label: "Expense #", ValueType: ValueString, Permission: "accounting.expenses.view", Sortable: true},
	{RecordType: "EXPENSE", Path: "expense.category", Label: "Category", ValueType: ValueString, Permission: "accounting.expenses.view", Sortable: true},
	{RecordType: "EXPENSE", Path: "expense.status", Label: "Status", ValueType: ValueStatus, Permission: "accounting.expenses.view", Sortable: true},
	{RecordType: "EXPENSE", Path: "expense.date", Label: "Date", ValueType: ValueDate, Permission: "accounting.expenses.view", Sortable: true},
	{RecordType: "EXPENSE", Path: "expense.amount", Label: "Amount", ValueType: ValueNumber, Permission: "accounting.expenses.view", Sortable: true},

	// === DISPATCHER_STATEMENT — backend-accounting dispatcher pay statements, gated accounting.pay_statements.view (DEV-6139) ===
	{RecordType: "DISPATCHER_STATEMENT", Path: "dispatcherStatement.number", Label: "Statement #", ValueType: ValueString, Permission: "accounting.pay_statements.view", Sortable: true},
	{RecordType: "DISPATCHER_STATEMENT", Path: "dispatcherStatement.status", Label: "Status", ValueType: ValueStatus, Permission: "accounting.pay_statements.view", Sortable: true},
	{RecordType: "DISPATCHER_STATEMENT", Path: "dispatcherStatement.netPay", Label: "Net pay", ValueType: ValueNumber, Permission: "accounting.pay_statements.view", Sortable: true},

	// === DRIVER_BALANCE — backend-accounting non-escrow driver balance accounts, gated drivers.balance.view (DEV-6139) ===
	{RecordType: "DRIVER_BALANCE", Path: "driverBalance.source", Label: "Kind", ValueType: ValueStatus, Permission: "drivers.balance.view", Sortable: true},
	{RecordType: "DRIVER_BALANCE", Path: "driverBalance.status", Label: "Status", ValueType: ValueStatus, Permission: "drivers.balance.view", Sortable: true},
	{RecordType: "DRIVER_BALANCE", Path: "driverBalance.remainingBalance", Label: "Remaining balance", ValueType: ValueNumber, Permission: "drivers.balance.view", Sortable: true},

	// === ASSET_CHARGE — backend-accounting asset & person charges, gated fleet.asset_charges.view (DEV-6139) ===
	{RecordType: "ASSET_CHARGE", Path: "assetCharge.status", Label: "Status", ValueType: ValueStatus, Permission: "fleet.asset_charges.view", Sortable: true},
	{RecordType: "ASSET_CHARGE", Path: "assetCharge.payer", Label: "Payer", ValueType: ValueStatus, Permission: "fleet.asset_charges.view", Sortable: true},
	{RecordType: "ASSET_CHARGE", Path: "assetCharge.kind", Label: "Kind", ValueType: ValueStatus, Permission: "fleet.asset_charges.view", Sortable: true},
	{RecordType: "ASSET_CHARGE", Path: "assetCharge.amount", Label: "Amount", ValueType: ValueNumber, Permission: "fleet.asset_charges.view", Sortable: true},

	// === DRIVER_CREW — tms-teams crew queries, gated teams.crews.view ===
	// Verified present in teams.graphqls (DriverCrewDetails), reachable via the
	// IMPLEMENTED getDriverCrewHistory / getAllCrews resolvers (getCrewByDispatcher
	// and getReassignment are the "not implemented" stubs — do NOT source from
	// them). Held=true: tms-teams is not a board-data federation hop yet, so these
	// are catalogued for the reporting engine but withheld from board columns.
	{RecordType: "DRIVER_CREW", Path: "driverCrew.primaryDriver.name", Label: "Primary driver", ValueType: ValueString, Permission: "teams.crews.view", Held: true},
	{RecordType: "DRIVER_CREW", Path: "driverCrew.secondaryDriver.name", Label: "Secondary driver", ValueType: ValueString, Permission: "teams.crews.view", Held: true},
	{RecordType: "DRIVER_CREW", Path: "driverCrew.truck.number", Label: "Truck #", ValueType: ValueString, Permission: "teams.crews.view", Held: true},
	{RecordType: "DRIVER_CREW", Path: "driverCrew.trailer.number", Label: "Trailer #", ValueType: ValueString, Permission: "teams.crews.view", Held: true},
	{RecordType: "DRIVER_CREW", Path: "driverCrew.status", Label: "Crew status", ValueType: ValueStatus, Permission: "teams.crews.view", Held: true},
}
