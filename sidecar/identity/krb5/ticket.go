package krb5

import (
	"errors"
	"fmt"
	"time"

	"github.com/jcmturner/gokrb5/v8/iana/nametype"
	"github.com/jcmturner/gokrb5/v8/krberror"
	"github.com/jcmturner/gokrb5/v8/messages"
	"github.com/jcmturner/gokrb5/v8/types"
)

// ticket is a Kerberos ticket, its session key, its end time and the
// client it speaks for.
type ticket struct {
	tkt messages.Ticket
	key types.EncryptionKey
	end time.Time

	realm string
	cname types.PrincipalName
}

// fetch returns a ticket for spn: one the ccache holds, or one the KDC
// issues. It runs the steps of gokrb5's Client.GetServiceTicket with
// gokrb5's own exchanges, because that call returns no end time and the
// client gives no other way to read it.
func (i *initiator) fetch(spn string) (ticket, error) {
	if i.person != nil {
		return i.s4u(spn)
	}

	// gokrb5 uses a service ticket of the ccache from its start time on.
	if t, start, ok := i.cached(spn); ok && time.Now().After(start) {
		return t, nil
	}

	tgt, err := i.tgt()
	if err != nil {
		return ticket{}, err
	}

	sname, realm := i.service(spn)

	// A service of another realm needs that realm's TGT, which the
	// client's own realm issues.
	if realm != i.realm {
		krbtgt := types.PrincipalName{NameType: nametype.KRB_NT_SRV_INST, NameString: []string{"krbtgt", realm}}

		tgt, err = i.exchange(krbtgt, i.realm, tgt)
		if err != nil {
			return ticket{}, err
		}
	}

	return i.exchange(sname, realm, tgt)
}

// service returns the principal of spn and its realm: the one krb5.conf
// maps its host to, or the client's.
func (i *initiator) service(spn string) (types.PrincipalName, string) {
	sname := types.NewPrincipalName(nametype.KRB_NT_PRINCIPAL, spn)

	realm := i.client.Config.ResolveRealm(sname.NameString[len(sname.NameString)-1])
	if realm == "" {
		realm = i.realm
	}

	return sname, realm
}

// tgt returns the ticket-granting ticket of the client's realm: the one
// the ccache holds, or one the KDC issues for the keytab's key.
func (i *initiator) tgt() (ticket, error) {
	if i.ccache != nil {
		t, _, ok := i.cached("krbtgt/" + i.realm)
		if !ok {
			return ticket{}, fmt.Errorf("ccache %s holds no TGT that is valid now", i.file)
		}

		return t, nil
	}

	req, err := messages.NewASReqForTGT(i.realm, i.client.Config, i.cname)
	if err != nil {
		return ticket{}, fmt.Errorf("as-req: %w", err)
	}

	rep, err := i.client.ASExchange(i.realm, req, 0)
	if err != nil {
		return ticket{}, err
	}

	return i.own(rep.Ticket, rep.DecryptedEncPart.Key, rep.DecryptedEncPart.EndTime), nil
}

// cached returns a ticket the ccache holds for a server and that is before
// its end time, with its start time.
func (i *initiator) cached(server string) (ticket, time.Time, bool) {
	if i.ccache == nil {
		return ticket{}, time.Time{}, false
	}

	now := time.Now()

	for _, c := range i.ccache.GetEntries() {
		if c.Server.PrincipalName.PrincipalNameString() != server || !now.Before(c.EndTime) {
			continue
		}

		var tkt messages.Ticket
		if err := tkt.Unmarshal(c.Ticket); err != nil {
			continue
		}

		return i.own(tkt, c.Key, c.EndTime), c.StartTime, true
	}

	return ticket{}, time.Time{}, false
}

// exchange asks the KDC of realm for a ticket to sname, with a TGT.
func (i *initiator) exchange(sname types.PrincipalName, realm string, tgt ticket) (ticket, error) {
	_, rep, err := i.client.TGSREQGenerateAndExchange(sname, realm, tgt.tkt, tgt.key, false)
	if err != nil {
		return ticket{}, err
	}

	return i.own(rep.Ticket, rep.DecryptedEncPart.Key, rep.DecryptedEncPart.EndTime), nil
}

// own is a ticket that speaks for the client's own principal.
func (i *initiator) own(tkt messages.Ticket, key types.EncryptionKey, end time.Time) ticket {
	return ticket{tkt: tkt, key: key, end: end, realm: i.realm, cname: i.cname}
}

// kdcDown reports a failure to reach the KDC: no address, no connection,
// no answer. gokrb5 gives these the root cause NetworkingError. An answer
// of the KDC never has it: a KRB error has KDCError.
func kdcDown(err error) bool {
	var k krberror.Krberror

	return errors.As(err, &k) && k.RootCause == krberror.NetworkingError
}
