package policy

import "log/slog"

// redacted is what a Secret prints in place of its value.
const redacted = "[REDACTED]"

// Secret is a value a policy decision hands over for the upstream alone.
//
// A Verdict travels through the chain, the gate and the audit builders, and
// any of them may print it whole. The type prints, marshals and logs a mark
// in place of the value, so only the one call that names Reveal reads it.
// analyzer.Secret does the same for a provider key; this package cannot
// import it.
type Secret struct {
	value string
}

// NewSecret wraps value.
func NewSecret(value string) Secret { return Secret{value: value} }

// Reveal returns the value. Every call site is a place the value can
// escape: keep it to the line that writes it upstream.
func (s Secret) Reveal() string { return s.value }

// IsZero reports a secret that holds nothing.
func (s Secret) IsZero() bool { return s.value == "" }

// String covers %v and %s, on a Secret and on a struct that holds one.
func (s Secret) String() string {
	if s.value == "" {
		return ""
	}

	return redacted
}

// GoString covers %#v, which does not read String.
func (s Secret) GoString() string { return s.String() }

// MarshalText covers encoding/json and every text encoder.
func (s Secret) MarshalText() ([]byte, error) { return []byte(s.String()), nil }

// LogValue covers log/slog.
func (s Secret) LogValue() slog.Value { return slog.StringValue(s.String()) }
