// Package integrationhealth defines the shared connection-health contract and
// 2-consecutive-failure state machine for external integrations (BL §3.16 Rule 4, §18.1b).
package integrationhealth

import (
	"database/sql/driver"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// Status represents the standardized connection health of an external integration.
type Status string

const (
	StatusNotConnected Status = "NOT_CONNECTED"
	StatusConnected    Status = "CONNECTED"
	StatusDegraded     Status = "DEGRADED"
	StatusAuthExpired  Status = "AUTH_EXPIRED"
	StatusDisabled     Status = "DISABLED"
)

// AllStatuses lists every valid IntegrationHealthStatus value.
var AllStatuses = []Status{
	StatusNotConnected,
	StatusConnected,
	StatusDegraded,
	StatusAuthExpired,
	StatusDisabled,
}

// IsValid reports whether s is a recognized integration health status.
func (s Status) IsValid() bool {
	switch s {
	case StatusNotConnected, StatusConnected, StatusDegraded, StatusAuthExpired, StatusDisabled:
		return true
	default:
		return false
	}
}

// String returns the canonical GraphQL / SQL representation of s.
func (s Status) String() string {
	return string(s)
}

// Value implements driver.Valuer for database/sql and GORM.
func (s Status) Value() (driver.Value, error) {
	if !s.IsValid() {
		return nil, fmt.Errorf("invalid integration health status %q", string(s))
	}
	return string(s), nil
}

// Scan implements sql.Scanner for database/sql and GORM.
func (s *Status) Scan(src any) error {
	if src == nil {
		*s = StatusNotConnected
		return nil
	}
	var raw string
	switch v := src.(type) {
	case string:
		raw = v
	case []byte:
		raw = string(v)
	default:
		return fmt.Errorf("unsupported integration health status type %T", src)
	}
	parsed := Status(strings.TrimSpace(raw))
	if !parsed.IsValid() {
		return fmt.Errorf("invalid integration health status %q", raw)
	}
	*s = parsed
	return nil
}

// UnmarshalGQL implements graphql.Unmarshaler for gqlgen enum binding.
func (s *Status) UnmarshalGQL(v any) error {
	str, ok := v.(string)
	if !ok {
		return fmt.Errorf("integration health status must be a string")
	}
	parsed := Status(str)
	if !parsed.IsValid() {
		return fmt.Errorf("%q is not a valid IntegrationHealthStatus", str)
	}
	*s = parsed
	return nil
}

// MarshalGQL implements graphql.Marshaler for gqlgen enum binding.
func (s Status) MarshalGQL(w io.Writer) {
	_, _ = io.WriteString(w, strconv.Quote(string(s)))
}
