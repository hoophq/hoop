package krb5

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"sync"
	"time"

	codectypes "github.com/hoophq/libhoop/v2/codec/types"
	"github.com/jcmturner/gofork/encoding/asn1"
	"github.com/jcmturner/gokrb5/v8/asn1tools"
	"github.com/jcmturner/gokrb5/v8/client"
	"github.com/jcmturner/gokrb5/v8/credentials"
	"github.com/jcmturner/gokrb5/v8/crypto"
	"github.com/jcmturner/gokrb5/v8/gssapi"
	"github.com/jcmturner/gokrb5/v8/iana/chksumtype"
	"github.com/jcmturner/gokrb5/v8/iana/flags"
	"github.com/jcmturner/gokrb5/v8/iana/keyusage"
	"github.com/jcmturner/gokrb5/v8/messages"
	"github.com/jcmturner/gokrb5/v8/spnego"
	"github.com/jcmturner/gokrb5/v8/types"
)

// initiator implements codectypes.GSSInitiator over one gokrb5 client. One
// Initiate is one upstream login: it fetches the service ticket and builds
// the context that speaks for it.
type initiator struct {
	client *client.Client
	ccache *credentials.CCache // nil with a keytab

	// file and principal name the identity a kept ticket belongs to: the
	// ccache or keytab path, and the client principal it gave. With S4U
	// the principal is the person.
	file      string
	principal string

	// realm and cname are the client principal as an authenticator names
	// it. They outlive the client.
	realm string
	cname types.PrincipalName

	// person is set with S4U: the client is the service account, and each
	// service ticket is in this person's name.
	person *person

	name string // the pool entry, for the log
	kept *tickets

	// mu guards the fields below and the client's destruction.
	mu       sync.Mutex
	requests int
	released bool
}

// newInitiator wraps a client built from file, a ccache (cc) or a keytab
// (cc is nil), for the principal the file gave.
func newInitiator(cl *client.Client, cc *credentials.CCache, file, principal string) *initiator {
	return &initiator{
		client:    cl,
		ccache:    cc,
		file:      file,
		principal: principal,
		realm:     cl.Credentials.Domain(),
		cname:     cl.Credentials.CName(),
	}
}

// Initiate obtains a service ticket for spn (a TGT first, with a keytab)
// and returns a context whose first Step yields the initial token. gokrb5
// takes no context, so the KDC exchange runs on its own goroutine and ctx
// bounds the wait; gokrb5's own socket timeouts end the goroutine after an
// abandoned wait, and the client lives until then.
//
// The last ticket of this identity for spn is kept. When the KDC does not
// answer, the kept ticket is presented with a new authenticator, until its
// end time. With a ticket kept, the wait for the KDC is bounded.
func (i *initiator) Initiate(ctx context.Context, spn string) (codectypes.GSSContext, error) {
	type fetched struct {
		ticket
		err error
	}
	ch := make(chan fetched, 1)
	key := ticketKey{file: i.file, principal: i.principal, spn: spn}

	var bound <-chan time.Time
	if i.kept.holds(key) {
		timer := time.NewTimer(i.kept.wait)
		defer timer.Stop()

		bound = timer.C
	}

	i.mu.Lock()
	i.requests++
	i.mu.Unlock()

	go func() {
		defer i.requestDone()

		t, err := i.fetch(spn)
		i.kept.record(key, i.name, t, err)
		ch <- fetched{ticket: t, err: err}
	}()

	for {
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("kerberos: service ticket for %s: %w", spn, ctx.Err())

		case <-bound:
			// A nil channel never fires: when nothing is kept any more,
			// the login waits as one with no kept ticket does.
			bound = nil

			if t, ok := i.kept.present(key, i.name, i.kept.noAnswer()); ok {
				return newContext(t)
			}

		case f := <-ch:
			if f.err == nil {
				return newContext(f.ticket)
			}

			if kdcDown(f.err) {
				if t, ok := i.kept.present(key, i.name, f.err); ok {
					return newContext(t)
				}
			}

			return nil, fmt.Errorf("kerberos: service ticket for %s: %w", spn, f.err)
		}
	}
}

// release destroys the client now, or when its last ticket request ends:
// gokrb5's Destroy is not safe beside a request.
func (i *initiator) release() {
	i.mu.Lock()
	defer i.mu.Unlock()

	i.released = true
	if i.requests == 0 {
		i.client.Destroy()
	}
}

func (i *initiator) requestDone() {
	i.mu.Lock()
	defer i.mu.Unlock()

	i.requests--
	if i.released && i.requests == 0 {
		i.client.Destroy()
	}
}

// gssContext is one SPNEGO exchange: the NegTokenInit carrying an AP-REQ
// with mutual authentication required, then the server's NegTokenResp
// carrying the AP-REP that proves it holds the service key. SPNEGO rather
// than the bare krb5 mechanism because SQL Server speaks only SPNEGO and a
// Postgres built on MIT or Heimdal accepts it through the mechglue.
type gssContext struct {
	key  types.EncryptionKey
	auth types.Authenticator
	init []byte
	sent bool
	done bool
}

// contextFlags are the RFC 4121 checksum flags the initiator requests.
// Mutual is what makes the server answer with an AP-REP; without it a
// forged server could accept the ticket and never prove itself.
const contextFlags = gssapi.ContextFlagMutual | gssapi.ContextFlagInteg | gssapi.ContextFlagConf

var (
	tokIDAPReq = []byte{0x01, 0x00}
	tokIDAPRep = []byte{0x02, 0x00}
)

// newContext builds the context that presents a ticket for the client it
// speaks for, with an authenticator of its own.
func newContext(t ticket) (*gssContext, error) {
	auth, err := types.NewAuthenticator(t.realm, t.cname)
	if err != nil {
		return nil, fmt.Errorf("kerberos: authenticator: %w", err)
	}
	auth.Cksum = types.Checksum{CksumType: chksumtype.GSSAPI, Checksum: gssChecksum(contextFlags)}
	apReq, err := messages.NewAPReq(t.tkt, t.key, auth)
	if err != nil {
		return nil, fmt.Errorf("kerberos: ap-req: %w", err)
	}
	types.SetFlag(&apReq.APOptions, flags.APOptionMutualRequired)
	apReqBytes, err := apReq.Marshal()
	if err != nil {
		return nil, fmt.Errorf("kerberos: ap-req: %w", err)
	}
	tok := spnego.SPNEGOToken{
		Init: true,
		NegTokenInit: spnego.NegTokenInit{
			MechTypes:      []asn1.ObjectIdentifier{gssapi.OIDKRB5.OID()},
			MechTokenBytes: krb5Token(tokIDAPReq, apReqBytes),
		},
	}
	init, err := tok.Marshal()
	if err != nil {
		return nil, fmt.Errorf("kerberos: negtokeninit: %w", err)
	}
	return &gssContext{key: t.key, auth: auth, init: init}, nil
}

// Step runs the exchange. The first call carries no peer token and returns
// the NegTokenInit; the second carries the server's reply and, when the
// AP-REP inside it matches the authenticator, reports the context done
// with no token to send. Any other shape is an error: a server that skips
// mutual authentication or asks for a further round is not one this
// initiator can trust.
func (c *gssContext) Step(in []byte) ([]byte, bool, error) {
	switch {
	case c.done:
		return nil, true, errors.New("kerberos: context is already established")
	case !c.sent:
		if len(in) != 0 {
			return nil, false, errors.New("kerberos: the first step carries no peer token")
		}
		c.sent = true
		return c.init, false, nil
	}
	if err := c.verifyReply(in); err != nil {
		return nil, false, err
	}
	c.done = true
	return nil, true, nil
}

// verifyReply accepts the server's token as a SPNEGO NegTokenResp or, from
// a server that answered the krb5 mechanism directly, a bare krb5 token.
func (c *gssContext) verifyReply(in []byte) error {
	if len(in) == 0 {
		return errors.New("kerberos: server sent no token for mutual authentication")
	}
	var neg spnego.SPNEGOToken
	if err := neg.Unmarshal(in); err != nil {
		var mech spnego.KRB5Token
		if mechErr := mech.Unmarshal(in); mechErr != nil {
			return fmt.Errorf("kerberos: server token: %w", err)
		}
		return c.verifyMechToken(mech)
	}
	if !neg.Resp {
		return errors.New("kerberos: server sent a NegTokenInit")
	}
	resp := neg.NegTokenResp
	switch resp.State() {
	case spnego.NegStateAcceptCompleted:
	case spnego.NegStateReject:
		return errors.New("kerberos: server rejected the negotiation")
	default:
		return fmt.Errorf("kerberos: unsupported negotiation state %d", resp.State())
	}
	if len(resp.SupportedMech) > 0 && !resp.SupportedMech.Equal(gssapi.OIDKRB5.OID()) && !resp.SupportedMech.Equal(gssapi.OIDMSLegacyKRB5.OID()) {
		return fmt.Errorf("kerberos: server chose mechanism %s", resp.SupportedMech)
	}
	if len(resp.ResponseToken) == 0 {
		return errors.New("kerberos: server completed without mutual authentication")
	}
	var mech spnego.KRB5Token
	if err := mech.Unmarshal(resp.ResponseToken); err != nil {
		return fmt.Errorf("kerberos: server mechanism token: %w", err)
	}
	return c.verifyMechToken(mech)
}

func (c *gssContext) verifyMechToken(mech spnego.KRB5Token) error {
	switch {
	case mech.IsKRBError():
		return fmt.Errorf("kerberos: server error: %w", mech.KRBError)
	case mech.IsAPRep():
		return c.verifyAPRep(mech.APRep)
	}
	return errors.New("kerberos: server token is not an ap-rep")
}

// verifyAPRep decrypts the AP-REP with the ticket's session key and checks
// it echoes the authenticator's time, which is what proves the server
// holds the service key and answered this exchange.
func (c *gssContext) verifyAPRep(rep messages.APRep) error {
	plain, err := crypto.DecryptEncPart(rep.EncPart, c.key, keyusage.AP_REP_ENCPART)
	if err != nil {
		return fmt.Errorf("kerberos: ap-rep: %w", err)
	}
	var part messages.EncAPRepPart
	if err := part.Unmarshal(plain); err != nil {
		return fmt.Errorf("kerberos: ap-rep: %w", err)
	}
	if part.CTime.Unix() != c.auth.CTime.Unix() || part.Cusec != c.auth.Cusec {
		return errors.New("kerberos: ap-rep does not answer this authenticator")
	}
	return nil
}

// krb5Token wraps a Kerberos message as an RFC 4121 InitialContextToken:
// the krb5 mechanism OID, the two-byte token id, the message, under
// application tag 0.
func krb5Token(tokID, msg []byte) []byte {
	b, _ := asn1.Marshal(gssapi.OIDKRB5.OID())
	b = append(b, tokID...)
	b = append(b, msg...)
	return asn1tools.AddASNAppTag(b, 0)
}

// gssChecksum is the RFC 4121 section 4.1.1 authenticator checksum: a
// 16-byte length, 16 zero bytes of channel binding, the flags.
func gssChecksum(flags uint32) []byte {
	b := make([]byte, 24)
	binary.LittleEndian.PutUint32(b[0:4], 16)
	binary.LittleEndian.PutUint32(b[20:24], flags)
	return b
}
