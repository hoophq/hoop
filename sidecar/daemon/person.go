package daemon

import (
	"regexp"
	"strings"
)

// PersonPlaceholder is what a pool entry writes where the person's name
// goes. One entry then serves every person.
const PersonPlaceholder = "{person}"

// personPattern is what a placeholder accepts. The name becomes part of a
// path, a secret name or a principal, so it holds no separator.
var personPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._@+-]*$`)

// IsPerPerson reports a value that holds the placeholder.
func IsPerPerson(value string) bool {
	return strings.Contains(value, PersonPlaceholder)
}

// ExpandPerson writes person in place of every placeholder of value. A
// value with a placeholder and no person refuses the login, and so does a
// person the placeholder cannot carry: a shared credential is never the
// fallback.
func ExpandPerson(value, person string) (string, error) {
	if !IsPerPerson(value) {
		return value, nil
	}

	if person == "" {
		return "", Refused("the credential is per person, and this login names no person")
	}

	if !personPattern.MatchString(person) || strings.Contains(person, "..") {
		return "", Refused("the person %q holds a character a per-person credential cannot carry", person)
	}

	return strings.ReplaceAll(value, PersonPlaceholder, person), nil
}
