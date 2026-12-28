package postgresql

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// AsPublicError must translate raw constraint violations into clean 4xx public
// errors, and never leak the SQLSTATE code or the constraint name to the user.
func TestAsPublicError(t *testing.T) {
	const constraintName = "orders_customer_id_fkey"

	cases := []struct {
		name        string
		code        string
		detail      string
		wantStatus  int
		wantMessage string
	}{
		// Insert-side FK: the referenced parent row does not exist.
		{
			name:        "foreign key insert-side (not present)",
			code:        PgForeignKeyViolationCode,
			detail:      "Key (customer_id)=(99) is not present in table \"customers\".",
			wantStatus:  http.StatusBadRequest,
			wantMessage: "A referenced record was not found.",
		},
		// Delete-side FK: the row being deleted is still referenced by a child row.
		{
			name:        "foreign key delete-side (still referenced)",
			code:        PgForeignKeyViolationCode,
			detail:      "Key (id)=(1) is still referenced from table \"external_fuel_applications\".",
			wantStatus:  http.StatusBadRequest,
			wantMessage: "This record cannot be deleted because it is still in use.",
		},
		{"unique", PgUniqueViolationCode, "", http.StatusConflict, ""},
		{"exclusion", PgExclusionViolationCode, "", http.StatusConflict, ""},
		{"check", PgCheckViolationCode, "", http.StatusBadRequest, ""},
		{"not null", PgNotNullViolationCode, "", http.StatusBadRequest, ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pub, ok := AsPublicError(&pgconn.PgError{Code: tc.code, ConstraintName: constraintName, Detail: tc.detail})
			if !ok {
				t.Fatalf("AsPublicError(code=%s) ok = false, want true", tc.code)
			}
			if got := pub.ErrorStatus(); got != tc.wantStatus {
				t.Errorf("ErrorStatus() = %d, want %d", got, tc.wantStatus)
			}

			msg := pub.UserMessage()
			if msg == "" {
				t.Error("UserMessage() is empty")
			}
			if strings.Contains(msg, tc.code) {
				t.Errorf("UserMessage() = %q leaks SQLSTATE %q", msg, tc.code)
			}
			if strings.Contains(msg, constraintName) {
				t.Errorf("UserMessage() = %q leaks constraint name %q", msg, constraintName)
			}
			if tc.wantMessage != "" && msg != tc.wantMessage {
				t.Errorf("UserMessage() = %q, want %q", msg, tc.wantMessage)
			}

			// The constraint name must still be available for ops in the technical message.
			if !strings.Contains(pub.Error(), constraintName) {
				t.Errorf("Error() = %q, want it to contain constraint name %q", pub.Error(), constraintName)
			}
		})
	}
}

func TestAsPublicError_NonPgError(t *testing.T) {
	pub, ok := AsPublicError(errors.New("boom"))
	if ok {
		t.Errorf("AsPublicError(non-pg) ok = true, want false")
	}
	if pub != nil {
		t.Errorf("AsPublicError(non-pg) pub = %v, want nil", pub)
	}
}

// An unrecognized SQLSTATE (e.g. serialization failure, undefined column,
// connection or shutdown error) is a server fault, not a user-input error, and
// must fall through to 5xx default handling.
func TestAsPublicError_UnrecognizedCode(t *testing.T) {
	for _, code := range []string{"40001", "42703", "08006", "57P01"} {
		t.Run(code, func(t *testing.T) {
			pub, ok := AsPublicError(&pgconn.PgError{Code: code})
			if ok || pub != nil {
				t.Errorf("AsPublicError(code=%s) = (%v, %v), want (nil, false)", code, pub, ok)
			}
		})
	}
}

// Class-22 data exceptions (value too long, numeric out of range, invalid text
// format, invalid date/time) must map to clean 400 messages without leaking
// SQLSTATE or Postgres column/type details (DEV-6372).
func TestAsPublicError_DataExceptions(t *testing.T) {
	cases := []struct {
		name        string
		code        string
		pgMessage   string
		wantMessage string
	}{
		{
			name:        "value too long (22001)",
			code:        PgStringDataRightTruncationCode,
			pgMessage:   "value too long for type character varying(20)",
			wantMessage: "One of the fields is too long. Shorten your input and try again.",
		},
		{
			name:        "numeric value out of range (22003)",
			code:        PgNumericValueOutOfRangeCode,
			pgMessage:   "numeric field overflow",
			wantMessage: "A number you entered is out of range.",
		},
		{
			name:        "invalid text representation (22P02)",
			code:        PgInvalidTextRepresentationCode,
			pgMessage:   "invalid input syntax for type uuid: \"bad\"",
			wantMessage: "One of the fields has an invalid format.",
		},
		{
			name:        "invalid datetime format (22007)",
			code:        PgInvalidDatetimeFormatCode,
			pgMessage:   "invalid input syntax for type timestamp: \"not-a-date\"",
			wantMessage: "Invalid date or time format.",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pub, ok := AsPublicError(&pgconn.PgError{Code: tc.code, Message: tc.pgMessage})
			if !ok {
				t.Fatalf("AsPublicError(code=%s) ok = false, want true", tc.code)
			}
			if got := pub.ErrorStatus(); got != http.StatusBadRequest {
				t.Errorf("ErrorStatus() = %d, want %d", got, http.StatusBadRequest)
			}
			msg := pub.UserMessage()
			if msg != tc.wantMessage {
				t.Errorf("UserMessage() = %q, want %q", msg, tc.wantMessage)
			}
			if strings.Contains(msg, tc.code) || strings.Contains(strings.ToUpper(msg), "SQLSTATE") {
				t.Errorf("UserMessage() = %q leaks SQLSTATE %q", msg, tc.code)
			}
			if !strings.Contains(pub.Error(), tc.pgMessage) {
				t.Errorf("Error() = %q, want it to retain technical detail %q", pub.Error(), tc.pgMessage)
			}
		})
	}
}
