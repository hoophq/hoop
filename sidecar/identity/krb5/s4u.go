package krb5

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"net"
	"strings"
	"time"

	"github.com/jcmturner/gofork/encoding/asn1"
	"github.com/jcmturner/gokrb5/v8/crypto"
	"github.com/jcmturner/gokrb5/v8/crypto/rfc4757"
	"github.com/jcmturner/gokrb5/v8/iana"
	"github.com/jcmturner/gokrb5/v8/iana/chksumtype"
	"github.com/jcmturner/gokrb5/v8/iana/errorcode"
	"github.com/jcmturner/gokrb5/v8/iana/flags"
	"github.com/jcmturner/gokrb5/v8/iana/keyusage"
	"github.com/jcmturner/gokrb5/v8/iana/msgtype"
	"github.com/jcmturner/gokrb5/v8/iana/nametype"
	"github.com/jcmturner/gokrb5/v8/iana/patype"
	"github.com/jcmturner/gokrb5/v8/krberror"
	"github.com/jcmturner/gokrb5/v8/messages"
	"github.com/jcmturner/gokrb5/v8/types"
)

// S4U (MS-SFU) in one realm: the service account gets a ticket to itself
// in a person's name (S4U2Self), then a ticket to the upstream with that
// ticket as evidence (S4U2Proxy). gokrb5 v8.4.4 has no S4U and refuses a
// reply for another client than the requester, so the exchange is here.

const (
	// Values of MS-SFU and MS-KILE that gokrb5 does not name.
	cnameInAddlTkt     = 14  // KDC option: the additional ticket names the client
	paPACOptions       = 167 // PA-PAC-OPTIONS
	resourceDelegation = 3   // PA-PAC-OPTIONS: resource-based delegation
	forUserKeyUsage    = 17  // the PA-FOR-USER checksum
	forUserPackage     = "Kerberos"

	kdcTimeout  = 5 * time.Second
	kdcMaxReply = 1 << 20
)

// person is the client an S4U request names.
type person struct {
	name  types.PrincipalName
	realm string
}

// personOf reads a pool entry's principal. In the service's own realm,
// or with none, it is a plain principal. Any other suffix is a UPN,
// which the KDC of the service's realm resolves.
func personOf(principal, realm string) person {
	name, suffix := splitPrincipal(principal)

	if suffix == "" || suffix == realm {
		return person{name: types.NewPrincipalName(nametype.KRB_NT_PRINCIPAL, name), realm: realm}
	}

	// One component: NewPrincipalName splits on a slash.
	upn := types.PrincipalName{NameType: nametype.KRB_NT_ENTERPRISE, NameString: []string{principal}}

	return person{name: upn, realm: realm}
}

func (p person) isUPN() bool { return p.name.NameType == nametype.KRB_NT_ENTERPRISE }

// String is the display form: name@REALM, or the UPN.
func (p person) String() string {
	if p.isUPN() {
		return p.name.PrincipalNameString()
	}

	return p.name.PrincipalNameString() + "@" + p.realm
}

// s4u returns a ticket for spn in the person's name.
func (i *initiator) s4u(spn string) (ticket, error) {
	sname, realm := i.service(spn)
	if realm != i.realm {
		return ticket{}, fmt.Errorf("%s is in realm %s, and delegation works in the service's realm %s only", spn, realm, i.realm)
	}

	tgt, err := i.tgt()
	if err != nil {
		return ticket{}, err
	}

	evidence, err := i.s4uSelf(tgt)
	if err != nil {
		return ticket{}, fmt.Errorf("ticket in the name of %s: %w", i.person, err)
	}

	t, err := i.s4uProxy(tgt, evidence, sname)
	if err != nil {
		return ticket{}, fmt.Errorf("delegation for %s: %w", i.person, err)
	}

	return t, nil
}

// s4uSelf asks for a ticket to the service itself in the person's name.
func (i *initiator) s4uSelf(tgt ticket) (ticket, error) {
	pa, err := paForUser(*i.person, tgt.key)
	if err != nil {
		return ticket{}, err
	}

	req, err := i.tgsReq(i.cname, tgt, types.PADataSequence{pa}, nil)
	if err != nil {
		return ticket{}, err
	}

	rep, err := i.tgs(req, tgt.key)
	if err != nil {
		return ticket{}, err
	}

	// The KDC maps a UPN to a principal, so its name is not known here. A
	// KDC without S4U ignores PA-FOR-USER and answers for the service.
	if i.person.isUPN() {
		if sameName(rep.CName, i.cname) {
			return ticket{}, fmt.Errorf("the KDC answered for the service %s", rep.CName.PrincipalNameString())
		}
	} else if err := checkClient(rep, i.person.name, i.person.realm); err != nil {
		return ticket{}, err
	}

	return replyTicket(rep), nil
}

// s4uProxy asks for a ticket to sname for the client the evidence names.
func (i *initiator) s4uProxy(tgt, evidence ticket, sname types.PrincipalName) (ticket, error) {
	pacOptions, err := paPACOptionsRBCD()
	if err != nil {
		return ticket{}, err
	}

	req, err := i.tgsReq(sname, tgt, types.PADataSequence{pacOptions}, &evidence.tkt)
	if err != nil {
		return ticket{}, err
	}

	rep, err := i.tgs(req, tgt.key)
	if err != nil {
		var refused messages.KRBError
		if errors.As(err, &refused) && (refused.ErrorCode == errorcode.KDC_ERR_BADOPTION || refused.ErrorCode == errorcode.KDC_ERR_POLICY) {
			service := i.cname.PrincipalNameString() + "@" + i.realm

			return ticket{}, fmt.Errorf("%w; allow %s to delegate to %s, with protocol transition, in the directory", err, service, sname.PrincipalNameString())
		}

		return ticket{}, err
	}

	if err := checkClient(rep, evidence.cname, evidence.realm); err != nil {
		return ticket{}, err
	}

	return replyTicket(rep), nil
}

func replyTicket(rep messages.TGSRep) ticket {
	return ticket{
		tkt:   rep.Ticket,
		key:   rep.DecryptedEncPart.Key,
		end:   rep.DecryptedEncPart.EndTime,
		realm: rep.CRealm,
		cname: rep.CName,
	}
}

// checkClient refuses a reply for another client than the asked one.
func checkClient(rep messages.TGSRep, name types.PrincipalName, realm string) error {
	if sameName(rep.CName, name) && rep.CRealm == realm {
		return nil
	}

	return fmt.Errorf("the KDC answered for %s@%s, not for %s@%s",
		rep.CName.PrincipalNameString(), rep.CRealm, name.PrincipalNameString(), realm)
}

// sameName ignores case: Active Directory answers with the stored case.
func sameName(a, b types.PrincipalName) bool {
	if len(a.NameString) != len(b.NameString) {
		return false
	}

	for n := range a.NameString {
		if !strings.EqualFold(a.NameString[n], b.NameString[n]) {
			return false
		}
	}

	return true
}

// forUser is PA-FOR-USER of MS-SFU 2.2.1.
type forUser struct {
	UserName    types.PrincipalName `asn1:"explicit,tag:0"`
	UserRealm   string              `asn1:"generalstring,explicit,tag:1"`
	Cksum       types.Checksum      `asn1:"explicit,tag:2"`
	AuthPackage string              `asn1:"generalstring,explicit,tag:3"`
}

func paForUser(p person, key types.EncryptionKey) (types.PAData, error) {
	sum, err := forUserChecksum(p, key)
	if err != nil {
		return types.PAData{}, fmt.Errorf("pa-for-user: %w", err)
	}

	value, err := asn1.Marshal(forUser{
		UserName:    p.name,
		UserRealm:   p.realm,
		Cksum:       types.Checksum{CksumType: chksumtype.KERB_CHECKSUM_HMAC_MD5, Checksum: sum},
		AuthPackage: forUserPackage,
	})
	if err != nil {
		return types.PAData{}, fmt.Errorf("pa-for-user: %w", err)
	}

	return types.PAData{PADataType: patype.PA_FOR_USER, PADataValue: value}, nil
}

// forUserChecksum is HMAC-MD5 for a session key of any type.
func forUserChecksum(p person, key types.EncryptionKey) ([]byte, error) {
	data := binary.LittleEndian.AppendUint32(nil, uint32(p.name.NameType))
	for _, part := range p.name.NameString {
		data = append(data, part...)
	}
	data = append(data, p.realm...)
	data = append(data, forUserPackage...)

	return rfc4757.Checksum(key.KeyValue, forUserKeyUsage, data)
}

// paPACOptionsRBCD tells the KDC that the client knows resource-based
// delegation, which the upstream's account allows instead of the service's.
func paPACOptionsRBCD() (types.PAData, error) {
	options := types.NewKrbFlags()
	types.SetFlag(&options, resourceDelegation)

	value, err := asn1.Marshal(struct {
		Flags asn1.BitString `asn1:"explicit,tag:0"`
	}{options})
	if err != nil {
		return types.PAData{}, fmt.Errorf("pa-pac-options: %w", err)
	}

	return types.PAData{PADataType: paPACOptions, PADataValue: value}, nil
}

// tgsReq builds a TGS request in the service's realm. The authenticator's
// checksum covers the body, so the body is complete before it: this is why
// messages.NewTGSReq cannot serve.
func (i *initiator) tgsReq(sname types.PrincipalName, tgt ticket, pa types.PADataSequence, evidence *messages.Ticket) (messages.TGSReq, error) {
	nonce, err := rand.Int(rand.Reader, big.NewInt(math.MaxInt32))
	if err != nil {
		return messages.TGSReq{}, fmt.Errorf("tgs-req: %w", err)
	}

	lib := i.client.Config.LibDefaults

	body := messages.KDCReqBody{
		KDCOptions: types.NewKrbFlags(),
		Realm:      i.realm,
		SName:      sname,
		Till:       time.Now().UTC().Add(lib.TicketLifetime),
		Nonce:      int(nonce.Int64()),
		EType:      lib.DefaultTGSEnctypeIDs,
	}
	types.SetFlag(&body.KDCOptions, flags.Forwardable)
	types.SetFlag(&body.KDCOptions, flags.Canonicalize)

	if evidence != nil {
		types.SetFlag(&body.KDCOptions, cnameInAddlTkt)
		body.AdditionalTickets = []messages.Ticket{*evidence}
	}

	proof, err := i.paTGSReq(body, tgt)
	if err != nil {
		return messages.TGSReq{}, fmt.Errorf("tgs-req: %w", err)
	}

	return messages.TGSReq{KDCReqFields: messages.KDCReqFields{
		PVNO:    iana.PVNO,
		MsgType: msgtype.KRB_TGS_REQ,
		PAData:  append(types.PADataSequence{proof}, pa...),
		ReqBody: body,
	}}, nil
}

// paTGSReq presents the TGT, with an authenticator over the body.
func (i *initiator) paTGSReq(body messages.KDCReqBody, tgt ticket) (types.PAData, error) {
	raw, err := body.Marshal()
	if err != nil {
		return types.PAData{}, err
	}

	etype, err := crypto.GetEtype(tgt.key.KeyType)
	if err != nil {
		return types.PAData{}, err
	}

	sum, err := etype.GetChecksumHash(tgt.key.KeyValue, raw, keyusage.TGS_REQ_PA_TGS_REQ_AP_REQ_AUTHENTICATOR_CHKSUM)
	if err != nil {
		return types.PAData{}, err
	}

	auth, err := types.NewAuthenticator(i.realm, i.cname)
	if err != nil {
		return types.PAData{}, err
	}
	auth.Cksum = types.Checksum{CksumType: etype.GetHashID(), Checksum: sum}

	apReq, err := messages.NewAPReq(tgt.tkt, tgt.key, auth)
	if err != nil {
		return types.PAData{}, err
	}

	value, err := apReq.Marshal()
	if err != nil {
		return types.PAData{}, err
	}

	return types.PAData{PADataType: patype.PA_TGS_REQ, PADataValue: value}, nil
}

// tgs sends a request and returns the decrypted reply. The caller checks
// which client the reply names.
func (i *initiator) tgs(req messages.TGSReq, key types.EncryptionKey) (messages.TGSRep, error) {
	raw, err := req.Marshal()
	if err != nil {
		return messages.TGSRep{}, err
	}

	answer, err := i.askKDC(raw)
	if err != nil {
		return messages.TGSRep{}, krberror.Errorf(err, krberror.NetworkingError, "no answer to the TGS_REQ")
	}

	// Wrapped, not a Krberror, which keeps the text only: s4uProxy reads
	// the code.
	var refused messages.KRBError
	if refused.Unmarshal(answer) == nil {
		return messages.TGSRep{}, fmt.Errorf("the KDC refused the request: %w", refused)
	}

	var rep messages.TGSRep
	if err := rep.Unmarshal(answer); err != nil {
		return messages.TGSRep{}, err
	}

	if err := rep.DecryptEncPart(key); err != nil {
		return messages.TGSRep{}, err
	}

	part := rep.DecryptedEncPart

	switch {
	case part.Nonce != req.ReqBody.Nonce:
		return messages.TGSRep{}, errors.New("the KDC's reply does not answer this request")

	case len(part.SName.NameString) == 0:
		return messages.TGSRep{}, errors.New("the KDC's reply names no service")

	case part.SName.NameString[0] == "krbtgt":
		return messages.TGSRep{}, fmt.Errorf("the KDC refers to another realm (%s), and delegation works in the service's realm %s only",
			part.SName.PrincipalNameString(), i.realm)

	case part.SRealm != i.realm || rep.Ticket.Realm != i.realm:
		return messages.TGSRep{}, fmt.Errorf("the KDC's ticket is of realm %s, not of %s", rep.Ticket.Realm, i.realm)
	}

	return rep, nil
}

// askKDC sends a request to the KDCs of the service's realm over TCP, in
// order, and returns the first answer.
func (i *initiator) askKDC(req []byte) ([]byte, error) {
	_, kdcs, err := i.client.Config.GetKDCs(i.realm, true)
	if err != nil {
		return nil, err
	}

	var failed []error

	// gokrb5 numbers the addresses from 1.
	for n := 1; n <= len(kdcs); n++ {
		answer, err := askTCP(kdcs[n], req)
		if err == nil {
			return answer, nil
		}

		failed = append(failed, fmt.Errorf("KDC %s: %w", kdcs[n], err))
	}

	return nil, errors.Join(failed...)
}

// askTCP is one exchange of RFC 4120 7.2.2: a 4-byte length, the message.
func askTCP(addr string, req []byte) ([]byte, error) {
	conn, err := net.DialTimeout("tcp", addr, kdcTimeout)
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	if err := conn.SetDeadline(time.Now().Add(kdcTimeout)); err != nil {
		return nil, err
	}

	framed := binary.BigEndian.AppendUint32(make([]byte, 0, 4+len(req)), uint32(len(req)))
	if _, err := conn.Write(append(framed, req...)); err != nil {
		return nil, err
	}

	var head [4]byte
	if _, err := io.ReadFull(conn, head[:]); err != nil {
		return nil, err
	}

	size := binary.BigEndian.Uint32(head[:])
	if size == 0 || size > kdcMaxReply {
		return nil, fmt.Errorf("a reply of %d bytes", size)
	}

	answer := make([]byte, size)
	if _, err := io.ReadFull(conn, answer); err != nil {
		return nil, err
	}

	return answer, nil
}
