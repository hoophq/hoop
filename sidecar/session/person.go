package session

import "context"

type personKey struct{}

// WithPerson returns ctx naming the person a credential is selected for:
// the verified caller of the login or the request. "" names none.
func WithPerson(ctx context.Context, person string) context.Context {
	return context.WithValue(ctx, personKey{}, person)
}

// PersonFrom returns the person WithPerson recorded, "" when there is none.
func PersonFrom(ctx context.Context) string {
	person, _ := ctx.Value(personKey{}).(string)

	return person
}
