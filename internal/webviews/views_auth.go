package webviews

import "errors"

// RecoveryMode selects which passkey recovery branch recovery.html renders.
type RecoveryMode string

const (
	// RecoveryModeRedeem renders the unauthenticated one-time recovery code entry form.
	RecoveryModeRedeem RecoveryMode = "redeem"
	// RecoveryModeGenerated renders the one-time printable display of newly generated codes.
	RecoveryModeGenerated RecoveryMode = "generated"
)

var errRecoverySecretSerialization = errors.New("webviews: refusing to serialize RecoveryPage with recovery codes")

// RecoveryPage is the view model for recovery.html.
// Value receivers redact Codes from formatting and serialization.
type RecoveryPage struct {
	Page  Page
	Mode  RecoveryMode
	Codes [][]byte
	Error string
}

// String redacts recovery codes.
func (p RecoveryPage) String() string {
	return "RecoveryPage{Mode:" + string(p.Mode) + ", Codes:<redacted>}"
}

// GoString redacts recovery codes.
func (p RecoveryPage) GoString() string {
	return "webviews.RecoveryPage{Mode:" + string(p.Mode) + ", Codes:<redacted>}"
}

// MarshalJSON refuses direct serialization so plaintext recovery codes never leak into logs or JSON.
func (p RecoveryPage) MarshalJSON() ([]byte, error) {
	return nil, errRecoverySecretSerialization
}

// MarshalText refuses direct serialization so plaintext recovery codes never leak into logs or text.
func (p RecoveryPage) MarshalText() ([]byte, error) {
	return nil, errRecoverySecretSerialization
}
