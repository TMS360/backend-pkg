package enums

// PermRcInboxRelease is the governed right of the RC inbox (DEV-5296): add a
// broker email domain that looks like another broker's domain, and unblock a
// sender or domain the company blocked as fraud. Admin and manager hold it by
// default; a dispatcher adding a lookalike domain is refused.
//
// FLAT on purpose: a dotted customers.* code would be covered by the customers
// module every office role holds.
const PermRcInboxRelease UserPermissionEnum = "rc_inbox_release"
