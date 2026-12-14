package enums

const (
	// PermTruckPnlView lets the holder read what every truck earned and cost:
	// the weekly Truck P&L table and the Fleet profit table in
	// backend-accounting (DEV-5462). Without it both queries are refused, and
	// pay statements are untouched.
	//
	// FLAT: a dotted `accounting.…` code is satisfied by the bare `accounting`
	// module, which manager, auditor and every floor role holding the module
	// carry too — the exact leak this right closes. Before it, both queries
	// asked for `accounting.pay_statements.view`, which a dispatcher needs to
	// work with statements.
	//
	// Seeded to admin, accounting and manager. Manager keeps truck money
	// because the Planning Board already shows managers truck P&L
	// (PM, 2026-12-11). Auditor and the built-in `other` role do not get it;
	// a company admin can tick it in Settings > Roles.
	PermTruckPnlView UserPermissionEnum = "truck_pnl_view"
)
