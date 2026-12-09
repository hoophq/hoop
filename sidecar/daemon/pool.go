package daemon

import (
	"slices"
	"strings"
)

// HasPool reports whether a lane terminates its login.
func (l ListenerConfig) HasPool() bool {
	return l.Credentials != nil && len(l.Credentials.Pool) > 0
}

// passthrough is the relay's Passthrough: a startup user the lane relays
// unchanged.
func passthrough(users []string) func(user string) bool {
	if len(users) == 0 {
		return nil
	}
	return func(user string) bool { return slices.Contains(users, user) }
}

// validateRuleKey refuses a When key the selector would never read.
func validateRuleKey(key string) bool {
	return strings.HasPrefix(key, "context.") && len(key) > len("context.")
}
