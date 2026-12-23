# sidecar/identity/krb5

Nested module on `github.com/jcmturner/gokrb5/v8`. From `init` it registers credential source `kerberos`.

`credentials.kerberos` names one of `cache` (a ccache the platform keeps fresh) or `keytab`, plus `config` (default `/etc/krb5.conf`). `Credential` reads the files on every call, so a rotated ccache or key takes effect at the next login, and returns `User: <principal>` and `GSS`, a `codectypes.GSSInitiator`. With a keytab the pool entry's `principal` is required and must be in the file; with a ccache it defaults to the ccache's principal and must match when set. `Release` destroys the client.

**A ccache per person.** `cache` can hold `{person}`, as in `/run/krb5/krb5cc_{person}`. `Credential` writes the person of the context (`session.PersonFrom`) in its place, so each person logs in upstream with a ccache of their own. A login that names no person is refused; no ccache is a shared fallback. A `cache` with no placeholder is one ccache for every login.

**S4U: a ticket per person from one keytab** (`s4u.go`). With `service`, the keytab holds the sidecar's own account, and the pool entry's `principal` is the person, as in `{person}`. Each login asks the KDC for a ticket to the service account in the person's name (S4U2Self), then for a ticket to the upstream with that ticket as evidence (S4U2Proxy).

- A `principal` with no realm, or in the service's realm, is a plain name. Any other suffix is a UPN, which the KDC maps to an account.
- The service account needs an SPN of its own; without one the KDC answers `KDC_ERR_S_PRINCIPAL_UNKNOWN`. The directory must allow it to delegate to the upstream's SPN, with protocol transition ("use any authentication protocol"). Resource-based delegation on the upstream's account is also requested.
- The upstream must be in the service's realm. A reply for another client than the asked one is refused.
- The S4U requests use TCP to the KDC.

`Initiate(ctx, spn)` fetches the service ticket (a TGT first, from the keytab). The context's first `Step(nil)` returns a SPNEGO NegTokenInit carrying an AP-REQ with mutual authentication required; the second `Step` takes the server's NegTokenResp (or a bare krb5 token), verifies the AP-REP against the authenticator and reports done. Any other reply is an error.

`Initiate` runs gokrb5's AS and TGS exchanges itself (`ticket.go`), in the order of `Client.GetServiceTicket`: that call returns no end time for the ticket, and the outage cache needs it.

**A KDC outage.** The source keeps the last service ticket of each identity (the ccache or keytab file and its principal) and service, in memory (`kept.go`). When the KDC does not answer (no address, no connection, no reply), a new login presents the kept ticket with a new authenticator. The rules:

- A kept ticket is never presented at or after its end time. The login then fails as it does with nothing kept.
- A KRB error is the KDC's answer (an unknown or revoked principal): it forgets the kept ticket and fails the login. So does any failure that is not an outage.
- With a ticket kept, the wait for the KDC is 3 seconds, because a login has 10. With none, the login waits as before.
- The first login of an outage logs `the KDC is down; the last service ticket stays in use`. The first success after it logs `the KDC answers again`.
- A restart forgets every kept ticket: a first login during an outage is still refused, unless the ccache holds the service ticket itself.

Link it with `_ "github.com/hoophq/hoop/sidecar/identity/krb5"`; `sidecar/cmd` does. A binary without it refuses `source: kerberos` at Validate.

Test: `CGO_ENABLED=0 go test ./...` here, with gokrb5's keytab and ccache fixtures, a forged AP-REP and an in-process KDC (`kdc_test.go`) that answers AS and TGS requests; no real KDC. `scripts/dev/kerberos-s4u-check.sh` runs the S4U test against a Samba domain controller in Docker. `make test-sidecar` reaches it through `go.work`.
