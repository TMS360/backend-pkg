package enums

const (
	// PermSafetyRewardPenaltyApprove gates approving or rejecting inspection
	// rewards, task bonuses, and violation penalties before they reach driver
	// or truck-owner pay statements.
	//
	// FLAT: office roles already hold the tasks module, so a dotted code would
	// be satisfied by module prefix matching. Held by admin and manager by
	// default; grantable to or revocable from any role or individual user.
	PermSafetyRewardPenaltyApprove UserPermissionEnum = "safety_reward_penalty_approve"
)
