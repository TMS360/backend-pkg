package enums

// PermRcGeminiUsageView gates reading the company's rate-confirmation Gemini
// usage totals (calls, tokens and USD cost) in backend-load (DEV-4336).
//
// FLAT on purpose: settings.integration.view is dotted under `settings`, which
// built-in roles including dispatcher hold via SettingsEntitiesWithoutCompany.
// Making this a standalone flat code keeps dispatchers out while letting admin,
// accounting and manager read usage by default and letting a company grant it
// to any custom role in Settings -> Roles without stacking @hasRole on the
// field (AUTHORIZATION.md).
const PermRcGeminiUsageView UserPermissionEnum = "rc_gemini_usage_view"
