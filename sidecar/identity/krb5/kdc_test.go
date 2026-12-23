package krb5

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jcmturner/gofork/encoding/asn1"
	"github.com/jcmturner/gokrb5/v8/crypto"
	"github.com/jcmturner/gokrb5/v8/crypto/rfc4757"
	"github.com/jcmturner/gokrb5/v8/iana"
	"github.com/jcmturner/gokrb5/v8/iana/asnAppTag"
	"github.com/jcmturner/gokrb5/v8/iana/errorcode"
	"github.com/jcmturner/gokrb5/v8/iana/etypeID"
	"github.com/jcmturner/gokrb5/v8/iana/keyusage"
	"github.com/jcmturner/gokrb5/v8/iana/msgtype"
	"github.com/jcmturner/gokrb5/v8/iana/nametype"
	"github.com/jcmturner/gokrb5/v8/iana/patype"
	"github.com/jcmturner/gokrb5/v8/keytab"
	"github.com/jcmturner/gokrb5/v8/messages"
	"github.com/jcmturner/gokrb5/v8/types"
)

const (
	testRealm  = "TEST.GOKRB5"
	otherRealm = "OTHER.TEST"
)

type kdcMode int

const (
	kdcAnswers kdcMode = iota
	kdcSilent          // takes the request and closes with no answer
	kdcHangs           // takes the request and holds the connection
	kdcRefuses         // answers with a KRB error

	kdcRefusesProxy // refuses S4U2Proxy: the service may not delegate
	kdcSwapsSelf    // answers S4U2Self for another client
	kdcSwapsProxy   // answers S4U2Proxy for another client
)

// fakeKDC answers AS and TGS requests over TCP with replies gokrb5
// verifies: the AS reply under the client's keytab key, a TGS reply under
// the session key of the TGT of its realm. Each ticket it issues holds a
// marker in place of the part only the service can read.
type fakeKDC struct {
	t  *testing.T
	ln net.Listener

	clientKey  types.EncryptionKey
	clientKVNO int
	tgtKey     types.EncryptionKey // session key of every TGT of testRealm
	crossKey   types.EncryptionKey // session key of the TGT for otherRealm

	mu       sync.Mutex
	mode     kdcMode
	lifetime time.Duration
	serial   int
	issued   map[string]types.EncryptionKey // ticket marker → session key
	evidence map[string]types.PrincipalName // marker of an S4U2Self ticket → its client
	stored   map[string]string              // name asked for → name in the directory
	forUser  types.PrincipalName            // the last name S4U2Self asked for
	asked    []string
	held     []net.Conn
}

func startKDC(t *testing.T, keytabPath string) *fakeKDC {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	k := &fakeKDC{
		t:        t,
		ln:       ln,
		tgtKey:   randomKey(t),
		crossKey: randomKey(t),
		lifetime: time.Hour,
		issued:   map[string]types.EncryptionKey{},
		evidence: map[string]types.PrincipalName{},
		stored:   map[string]string{},
	}

	kt, err := keytab.Load(keytabPath)
	if err != nil {
		t.Fatal(err)
	}

	client := types.NewPrincipalName(nametype.KRB_NT_PRINCIPAL, "testuser1")
	k.clientKey, k.clientKVNO, err = kt.GetEncryptionKey(client, testRealm, 0, etypeID.AES256_CTS_HMAC_SHA1_96)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = ln.Close()

		k.mu.Lock()
		defer k.mu.Unlock()

		for _, conn := range k.held {
			_ = conn.Close()
		}
	})

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}

			go k.serve(conn)
		}
	}()

	return k
}

func randomKey(t *testing.T) types.EncryptionKey {
	t.Helper()

	value := make([]byte, 32)
	if _, err := rand.Read(value); err != nil {
		t.Fatal(err)
	}

	return types.EncryptionKey{KeyType: etypeID.AES256_CTS_HMAC_SHA1_96, KeyValue: value}
}

// conf is a krb5.conf that sends both realms to this KDC, over TCP only.
func (k *fakeKDC) conf() string {
	addr := k.ln.Addr().String()

	return "[libdefaults]\n default_realm = " + testRealm + "\n dns_lookup_kdc = false\n udp_preference_limit = 1\n" +
		" default_tkt_enctypes = aes256-cts-hmac-sha1-96\n default_tgs_enctypes = aes256-cts-hmac-sha1-96\n" +
		"[realms]\n " + testRealm + " = {\n  kdc = " + addr + "\n }\n " + otherRealm + " = {\n  kdc = " + addr + "\n }\n" +
		"[domain_realm]\n .other.test = " + otherRealm + "\n"
}

func (k *fakeKDC) set(mode kdcMode) {
	k.mu.Lock()
	defer k.mu.Unlock()

	k.mode = mode
}

// requests returns what the KDC was asked since the last call.
func (k *fakeKDC) requests() []string {
	k.mu.Lock()
	defer k.mu.Unlock()

	asked := k.asked
	k.asked = nil

	return asked
}

func (k *fakeKDC) keyOf(marker string) types.EncryptionKey {
	k.mu.Lock()
	defer k.mu.Unlock()

	key, ok := k.issued[marker]
	if !ok {
		k.t.Fatalf("the KDC issued no ticket %q", marker)
	}

	return key
}

// keys returns every key the KDC holds or issued.
func (k *fakeKDC) keys() []types.EncryptionKey {
	k.mu.Lock()
	defer k.mu.Unlock()

	keys := []types.EncryptionKey{k.clientKey, k.tgtKey, k.crossKey}
	for _, key := range k.issued {
		keys = append(keys, key)
	}

	return keys
}

func (k *fakeKDC) serve(conn net.Conn) {
	size := make([]byte, 4)
	if _, err := io.ReadFull(conn, size); err != nil {
		_ = conn.Close()
		return
	}

	req := make([]byte, binary.BigEndian.Uint32(size))
	if _, err := io.ReadFull(conn, req); err != nil {
		_ = conn.Close()
		return
	}

	k.mu.Lock()
	mode := k.mode
	if mode == kdcHangs {
		k.held = append(k.held, conn)
	}
	k.mu.Unlock()

	if mode == kdcHangs {
		return
	}
	defer conn.Close()

	var rep []byte
	var err error

	switch {
	case mode == kdcSilent:
		return
	case mode == kdcRefuses:
		krbErr := messages.NewKRBError(types.PrincipalName{}, testRealm, errorcode.KDC_ERR_C_PRINCIPAL_UNKNOWN, "revoked")
		rep, err = krbErr.Marshal()
	case req[0]&0x1f == asnAppTag.ASREQ:
		rep, err = k.asRep(req)
	case req[0]&0x1f == asnAppTag.TGSREQ:
		rep, err = k.tgsRep(req, mode)
	default:
		err = fmt.Errorf("unknown request tag %#x", req[0])
	}
	if err != nil {
		k.t.Errorf("fake KDC: %v", err)
		return
	}

	binary.BigEndian.PutUint32(size, uint32(len(rep)))
	_, _ = conn.Write(append(size, rep...))
}

func (k *fakeKDC) asRep(b []byte) ([]byte, error) {
	var req messages.ASReq
	if err := req.Unmarshal(b); err != nil {
		return nil, err
	}
	body := req.ReqBody

	k.mu.Lock()
	k.asked = append(k.asked, "AS "+body.SName.PrincipalNameString()+"@"+body.Realm)
	k.mu.Unlock()

	enc, err := k.encPart(body, k.tgtKey, time.Now().Add(10*time.Hour), k.clientKey, keyusage.AS_REP_ENCPART, k.clientKVNO)
	if err != nil {
		return nil, err
	}

	rep := messages.ASRep{KDCRepFields: messages.KDCRepFields{
		PVNO:    iana.PVNO,
		MsgType: msgtype.KRB_AS_REP,
		CRealm:  body.Realm,
		CName:   body.CName,
		Ticket:  testTicket(body.SName, body.Realm, "tgt"),
		EncPart: enc,
	}}

	return rep.Marshal()
}

func (k *fakeKDC) tgsRep(b []byte, mode kdcMode) ([]byte, error) {
	var req messages.TGSReq
	if err := req.Unmarshal(b); err != nil {
		return nil, err
	}
	body := req.ReqBody

	delegated := types.IsFlagSet(&body.KDCOptions, cnameInAddlTkt)

	switch {
	case delegated && mode == kdcRefusesProxy:
		refused := messages.NewKRBError(body.SName, body.Realm, errorcode.KDC_ERR_BADOPTION, "not allowed to delegate")

		return refused.Marshal()

	case delegated:
		return k.proxyRep(req, mode)

	case req.PAData.Contains(patype.PA_FOR_USER):
		return k.selfRep(req, mode)
	}

	// The reply is under the session key of the TGT the request carries:
	// the TGT of the realm that is asked.
	tgtKey := k.tgtKey
	if body.Realm == otherRealm {
		tgtKey = k.crossKey
	}

	k.mu.Lock()
	k.asked = append(k.asked, "TGS "+body.SName.PrincipalNameString()+"@"+body.Realm)
	k.mu.Unlock()

	sessionKey := randomKey(k.t)
	if body.SName.NameString[0] == "krbtgt" {
		sessionKey = k.crossKey
	}

	_, rep, err := k.issue(body, body.CName, sessionKey, tgtKey)

	return rep, err
}

// issue answers a TGS request with a new ticket for client.
func (k *fakeKDC) issue(body messages.KDCReqBody, client types.PrincipalName, sessionKey, tgtKey types.EncryptionKey) (string, []byte, error) {
	k.mu.Lock()
	k.serial++
	marker := fmt.Sprintf("ticket-%d", k.serial)
	end := time.Now().Add(k.lifetime)
	k.issued[marker] = sessionKey
	k.mu.Unlock()

	enc, err := k.encPart(body, sessionKey, end, tgtKey, keyusage.TGS_REP_ENCPART_SESSION_KEY, 0)
	if err != nil {
		return "", nil, err
	}

	rep := messages.TGSRep{KDCRepFields: messages.KDCRepFields{
		PVNO:    iana.PVNO,
		MsgType: msgtype.KRB_TGS_REP,
		CRealm:  testRealm,
		CName:   client,
		Ticket:  testTicket(body.SName, body.Realm, marker),
		EncPart: enc,
	}}
	raw, err := rep.Marshal()

	return marker, raw, err
}

// selfRep answers S4U2Self: a ticket to the requester in the name that
// PA-FOR-USER asks for, as the directory stores it.
func (k *fakeKDC) selfRep(req messages.TGSReq, mode kdcMode) ([]byte, error) {
	if err := k.checkRequester(req); err != nil {
		return nil, err
	}

	var asked forUser
	for _, pa := range req.PAData {
		if pa.PADataType != patype.PA_FOR_USER {
			continue
		}
		if _, err := asn1.Unmarshal(pa.PADataValue, &asked); err != nil {
			return nil, err
		}
	}

	// MS-SFU 2.2.1, computed apart from the code under test.
	data := []byte{byte(asked.UserName.NameType), 0, 0, 0}
	data = append(data, strings.Join(asked.UserName.NameString, "")+asked.UserRealm+asked.AuthPackage...)

	sum, err := rfc4757.Checksum(k.tgtKey.KeyValue, 17, data)
	if err != nil {
		return nil, err
	}
	if asked.Cksum.CksumType != -138 || !bytes.Equal(asked.Cksum.Checksum, sum) {
		return nil, fmt.Errorf("the PA-FOR-USER checksum is %+v", asked.Cksum)
	}
	if asked.AuthPackage != "Kerberos" || asked.UserRealm != testRealm {
		return nil, fmt.Errorf("PA-FOR-USER = %+v", asked)
	}
	if req.ReqBody.SName.PrincipalNameString() != "testuser1" {
		return nil, fmt.Errorf("S4U2Self for a ticket to %s", req.ReqBody.SName.PrincipalNameString())
	}

	user := asked.UserName.PrincipalNameString()

	k.mu.Lock()
	k.asked = append(k.asked, "SELF "+user)
	k.forUser = asked.UserName
	if name, ok := k.stored[user]; ok {
		user = name
	}
	k.mu.Unlock()

	if mode == kdcSwapsSelf {
		user = "mallory"
	}
	client := types.NewPrincipalName(nametype.KRB_NT_PRINCIPAL, user)

	marker, rep, err := k.issue(req.ReqBody, client, randomKey(k.t), k.tgtKey)
	if err != nil {
		return nil, err
	}

	k.mu.Lock()
	k.evidence[marker] = client
	k.mu.Unlock()

	return rep, nil
}

// proxyRep answers S4U2Proxy: a ticket for the client of the evidence.
func (k *fakeKDC) proxyRep(req messages.TGSReq, mode kdcMode) ([]byte, error) {
	if err := k.checkRequester(req); err != nil {
		return nil, err
	}

	tickets := req.ReqBody.AdditionalTickets
	if len(tickets) != 1 {
		return nil, fmt.Errorf("S4U2Proxy with %d additional tickets", len(tickets))
	}

	k.mu.Lock()
	client, ok := k.evidence[string(tickets[0].EncPart.Cipher)]
	k.asked = append(k.asked, "PROXY "+client.PrincipalNameString()+" "+req.ReqBody.SName.PrincipalNameString())
	k.mu.Unlock()

	if !ok {
		return nil, errors.New("the evidence is not a ticket S4U2Self issued")
	}

	if mode == kdcSwapsProxy {
		client = types.NewPrincipalName(nametype.KRB_NT_PRINCIPAL, "mallory")
	}
	_, rep, err := k.issue(req.ReqBody, client, randomKey(k.t), k.tgtKey)

	return rep, err
}

// checkRequester reads the AP-REQ of a request: the service account sent
// it, and its checksum covers the whole body.
func (k *fakeKDC) checkRequester(req messages.TGSReq) error {
	var apReq messages.APReq
	if err := apReq.Unmarshal(req.PAData[0].PADataValue); err != nil {
		return err
	}
	if err := apReq.DecryptAuthenticator(k.tgtKey); err != nil {
		return err
	}
	auth := apReq.Authenticator

	if auth.CName.PrincipalNameString() != "testuser1" || auth.CRealm != testRealm {
		return fmt.Errorf("the requester is %s@%s", auth.CName.PrincipalNameString(), auth.CRealm)
	}

	body, err := req.ReqBody.Marshal()
	if err != nil {
		return err
	}
	etype, err := crypto.GetEtype(k.tgtKey.KeyType)
	if err != nil {
		return err
	}
	if !etype.VerifyChecksum(k.tgtKey.KeyValue, body, auth.Cksum.Checksum, keyusage.TGS_REQ_PA_TGS_REQ_AP_REQ_AUTHENTICATOR_CHKSUM) {
		return errors.New("the authenticator's checksum does not cover the body")
	}

	return nil
}

// encPart is the part of a KDC reply the client decrypts: the session key
// of the ticket and its times.
func (k *fakeKDC) encPart(body messages.KDCReqBody, sessionKey types.EncryptionKey, end time.Time, under types.EncryptionKey, usage uint32, kvno int) (types.EncryptedData, error) {
	now := time.Now().UTC().Truncate(time.Second)

	part := messages.EncKDCRepPart{
		Key:       sessionKey,
		LastReqs:  []messages.LastReq{{LRType: 0, LRValue: now}},
		Nonce:     body.Nonce,
		Flags:     types.NewKrbFlags(),
		AuthTime:  now,
		StartTime: now,
		EndTime:   end.UTC().Truncate(time.Second),
		SRealm:    body.Realm,
		SName:     body.SName,
	}

	plain, err := part.Marshal()
	if err != nil {
		return types.EncryptedData{}, err
	}

	return crypto.GetEncryptedData(plain, under, usage, kvno)
}

// testTicket is a ticket whose encrypted part is a marker: the client
// cannot read that part, so any bytes serve.
func testTicket(sname types.PrincipalName, realm, marker string) messages.Ticket {
	return messages.Ticket{
		TktVNO:  iana.PVNO,
		Realm:   realm,
		SName:   sname,
		EncPart: types.EncryptedData{EType: etypeID.AES256_CTS_HMAC_SHA1_96, KVNO: 1, Cipher: []byte(marker)},
	}
}

// cachedTicket is one credential of a test ccache.
type cachedTicket struct {
	server string
	marker string
	key    types.EncryptionKey
	end    time.Time
}

// writeCCache writes a version 4 credential cache for user@testRealm. The
// fixture of gokrb5 holds one principal and a TGT that expired long ago.
func writeCCache(t *testing.T, path, user string, tickets ...cachedTicket) {
	t.Helper()

	var b bytes.Buffer
	put := func(v any) {
		if err := binary.Write(&b, binary.BigEndian, v); err != nil {
			t.Fatal(err)
		}
	}
	data := func(d []byte) {
		put(uint32(len(d)))
		b.Write(d)
	}
	principal := func(nameType int32, name string) {
		parts := types.NewPrincipalName(nameType, name).NameString

		put(nameType)
		put(uint32(len(parts)))
		data([]byte(testRealm))

		for _, part := range parts {
			data([]byte(part))
		}
	}

	// Version 4, then a header with one field: the KDC time offset.
	b.Write([]byte{5, 4})
	put(uint16(12))
	put(uint16(1))
	put(uint16(8))
	b.Write(make([]byte, 8))

	principal(nametype.KRB_NT_PRINCIPAL, user)

	for _, c := range tickets {
		sname := types.NewPrincipalName(nametype.KRB_NT_SRV_INST, c.server)
		tkt := testTicket(sname, testRealm, c.marker)

		raw, err := tkt.Marshal()
		if err != nil {
			t.Fatal(err)
		}

		start := uint32(time.Now().Add(-time.Minute).Unix())

		principal(nametype.KRB_NT_PRINCIPAL, user)
		principal(nametype.KRB_NT_SRV_INST, c.server)
		put(uint16(c.key.KeyType))
		data(c.key.KeyValue)
		put(start)                // authtime
		put(start)                // starttime
		put(uint32(c.end.Unix())) // endtime
		put(uint32(0))            // renew_till
		put(uint8(0))             // is_skey
		put(uint32(0))            // ticket flags
		put(uint32(0))            // no addresses
		put(uint32(0))            // no authdata
		data(raw)
		data(nil) // no second ticket
	}

	if err := os.WriteFile(path, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}
