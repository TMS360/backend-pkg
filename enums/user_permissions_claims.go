package enums

const (
	// PermClaimsView lets the holder read claims and the incident details
	// (accident, other party / police, inspection) in backend-tasks, and the
	// matching rows in the task history (DEV-5344, DEV-5342, DEV-5343).
	// PermClaimsManage lets the holder create and change them, also on a
	// closed case.
	//
	// FLAT, like case_approve and truck_pnl_view. They used to be
	// `tasks.claims.view` / `tasks.claims.manage`; a dotted code under `tasks`
	// is satisfied by the bare `tasks` module, so every office role holding
	// the tasks area got them (PM, 2026-12-17). A flat code is matched
	// exactly: nothing implies it.
	//
	// Seeded to admin and manager only. A company admin can tick them for
	// another role in Settings > Roles. manage alone does not read; give view
	// together with manage.
	PermClaimsView   UserPermissionEnum = "claims_view"
	PermClaimsManage UserPermissionEnum = "claims_manage"
)
