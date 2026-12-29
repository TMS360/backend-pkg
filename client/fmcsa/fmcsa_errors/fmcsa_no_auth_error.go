package fmcsa_errors

// CompanyNoAuthError holds the context for a failed MC check. LegalName and
// OperatingStatus are what FMCSA answered; both are empty when the caller of
// NewCompanyNoAuthError had no answer at hand.
type CompanyNoAuthError struct {
	Status          int
	LegalName       string
	OperatingStatus string
}

func NewCompanyNoAuthError(status int) *CompanyNoAuthError {
	return &CompanyNoAuthError{Status: status}
}

// Error satisfies the error interface with a dynamic message
func (e *CompanyNoAuthError) Error() string {
	return "current Company Operating Authority Status is not valid for registration"
}
