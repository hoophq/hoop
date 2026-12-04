package login

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"net"

	pgauth "github.com/hoophq/libhoop/v2/codec/postgres/auth"
	codectypes "github.com/hoophq/libhoop/v2/codec/types"

	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/proxy"
)

func init() { proxy.RegisterLogin(inspect.Postgres, loginPostgres) }

// pgInvalidPassword is the SQLSTATE and text psql shows for a failed login.
// The relay says the same for every refusal, whatever the reason.
const pgInvalidPassword = "28P01"

// loginPostgres terminates a pgwire login on the relay.
//
// Client leg: the StartupMessage names the user. A pass-through user is
// dialed and forwarded unchanged. Any other user is asked for nothing: its
// first backend message is AuthenticationOk or an ErrorResponse.
//
// Upstream leg: a StartupMessage with the credential's user, the client's
// database, application_name, encoding, DateStyle and TimeZone (options and
// the rest stop here), then whatever the server asks for: cleartext, MD5,
// SCRAM, GSSAPI or nothing at all (trust, certificate). BackendKeyData is
// replaced with a pair of the relay's own so a CancelRequest, which arrives
// on a fresh connection, can be mapped back.
func loginPostgres(ctx context.Context, c *proxy.LoginConn) (proxy.LoginResult, error) {
	log := c.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	params, raw, err := pgauth.ReadStartup(c.Client)
	if err != nil {
		return proxy.LoginResult{}, fmt.Errorf("postgres login: startup: %w", err)
	}
	user := params["user"]

	if c.Passthrough != nil && c.Passthrough(user) {
		up, err := c.Dial(ctx, nil)
		if err != nil {
			return proxy.LoginResult{}, err
		}
		c.Upstream = up
		if err := c.Inspect(inspect.FromClient, raw); err != nil {
			return proxy.LoginResult{}, err
		}
		if _, err := up.Write(raw); err != nil {
			return proxy.LoginResult{}, err
		}
		return proxy.LoginResult{User: user}, nil
	}

	refuse := func(reason string) (proxy.LoginResult, error) {
		log.Debug("postgres login refused", "user", user, "reason", reason)
		msg := fmt.Sprintf("password authentication failed for user %q", user)
		_, _ = c.Client.Write(pgauth.ErrorResponse(pgInvalidPassword, msg))
		return proxy.LoginResult{User: user}, fmt.Errorf("%w: %s", proxy.ErrLoginRefused, msg)
	}

	cred, err := c.SelectCredential(ctx)
	if err != nil {
		if errors.Is(err, proxy.ErrLoginRefused) {
			return refuse(err.Error())
		}
		return proxy.LoginResult{}, fmt.Errorf("postgres login: select credential: %w", err)
	}
	// From here the credential is the relay's to release on failure.
	fail := func(err error) (proxy.LoginResult, error) {
		return proxy.LoginResult{User: user, Credential: cred}, err
	}

	up, err := c.Dial(ctx, &cred)
	if err != nil {
		return fail(err)
	}
	c.Upstream = up

	startup := pgauth.Startup(pgUpstreamParams(params, cred.User))
	if err := c.Inspect(inspect.FromClient, startup); err != nil {
		return fail(err)
	}
	if _, err := up.Write(startup); err != nil {
		return fail(err)
	}

	ucred := codectypes.UpstreamCredential{User: cred.User, Password: cred.Password, Cert: cred.Cert, GSS: cred.GSS}
	if err := pgauth.Authenticate(ctx, up, ucred, "postgres/"+pgHost(c.Lane.UpstreamAddr)); err != nil {
		var se *pgauth.ServerError
		if errors.As(err, &se) {
			log.Warn("postgres upstream login failed", "credential", cred.Name, "upstream_user", cred.User, "code", se.Code, "message", se.Message)
		} else {
			log.Warn("postgres upstream login failed", "credential", cred.Name, "upstream_user", cred.User, "err", err)
		}
		_, _ = c.Client.Write(pgauth.ErrorResponse("08006", "upstream authentication failed"))
		return fail(fmt.Errorf("postgres login: upstream: %w", err))
	}

	forward := func(pkt []byte) error {
		if err := c.Inspect(inspect.FromServer, pkt); err != nil {
			return err
		}
		_, err := c.Client.Write(pkt)
		return err
	}
	if err := forward(pgauth.AuthOk()); err != nil {
		return fail(err)
	}
	var cancel *proxy.CancelMapping
	for {
		typ, body, err := pgauth.ReadBackend(up)
		if err != nil {
			return fail(fmt.Errorf("postgres login: after ok: %w", err))
		}
		pkt := pgauth.Message(typ, body)
		switch typ {
		case pgauth.TagBackendKeyData:
			upPID, upKey, err := pgauth.ParseBackendKeyData(body)
			if err != nil {
				return fail(err)
			}
			pid, key, err := randomKeyData()
			if err != nil {
				return fail(err)
			}
			cancel = &proxy.CancelMapping{ClientPID: pid, ClientKey: key, UpstreamPID: upPID, UpstreamKey: upKey}
			pkt = pgauth.BackendKeyData(pid, key)
		case pgauth.TagErrorResponse:
			_ = forward(pkt)
			f := pgauth.ErrorFields(body)
			return fail(fmt.Errorf("postgres login: server error %s: %s", f['C'], f['M']))
		}
		if err := forward(pkt); err != nil {
			return fail(err)
		}
		if typ == pgauth.TagReadyForQuery {
			break
		}
	}
	return proxy.LoginResult{User: user, Credential: cred, Cancel: cancel}, nil
}

// pgUpstreamStartupParams are the client startup parameters a swapped login
// carries upstream. The rest, options above all, could set a role or a GUC
// the credential's boundary does not cover, so they stop here.
var pgUpstreamStartupParams = []string{"database", "application_name", "client_encoding", "DateStyle", "TimeZone"}

// pgUpstreamParams builds the upstream StartupMessage parameters for a
// swapped login: the allowlist from the client's, the credential's user,
// and replication only when the client turned it off.
func pgUpstreamParams(client map[string]string, user string) map[string]string {
	out := make(map[string]string, len(pgUpstreamStartupParams)+2)
	for _, k := range pgUpstreamStartupParams {
		if v, ok := client[k]; ok {
			out[k] = v
		}
	}
	if client["replication"] == "false" {
		out["replication"] = "false"
	}
	out["user"] = user
	if _, ok := out["database"]; !ok {
		// Postgres defaults the database to the login user. The client
		// expected its own name there, not the credential's.
		out["database"] = client["user"]
	}
	return out
}

// randomKeyData returns a pid and key for the client's BackendKeyData.
// Postgres pids are positive; the key is any 32 bits.
func randomKeyData() (pid, key int32, err error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return 0, 0, err
	}
	pid = int32(binary.BigEndian.Uint32(b[:4])&0x7fffffff) | 1
	key = int32(binary.BigEndian.Uint32(b[4:]))
	return pid, key, nil
}

// pgHost is the host part of the upstream address, for the GSS SPN.
func pgHost(addr string) string {
	if host, _, err := net.SplitHostPort(addr); err == nil {
		return host
	}
	return addr
}
