package enums

const (
	// PermTruckMoneyDetailsView lets the holder see what a truck cost and how it
	// is paid for: purchase, loan and lease terms (DEV-5413). Without it the
	// truck reads with no money details.
	//
	// FLAT: a dotted `accounting.…` code is satisfied by the `accounting`
	// module, which manager and auditor hold too.
	//
	// Seeded to admin and accounting.
	PermTruckMoneyDetailsView UserPermissionEnum = "truck_money_details_view"

	// PermTruckMoneyDetailsEdit lets the holder save a truck's purchase, loan
	// and lease terms (DEV-5413). Flat for the same reason as
	// PermTruckMoneyDetailsView; editing trucks (fleet.trucks.edit) does not
	// include it.
	PermTruckMoneyDetailsEdit UserPermissionEnum = "truck_money_details_edit"
)
