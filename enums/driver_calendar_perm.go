package enums

const (
	// PermDriverCalendarStatusEdit gates setting a driver's status across a
	// time range from the driver calendar (setDriverStatusRange in
	// backend-teams).
	//
	// FLAT: every built-in office role holds the shipments and drivers modules,
	// so a dotted code would be satisfied by module prefix matching and could
	// not restrict calendar status writes to admin, manager and hr.
	PermDriverCalendarStatusEdit UserPermissionEnum = "driver_calendar_status_edit"
)
