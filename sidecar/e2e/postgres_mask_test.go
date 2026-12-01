//go:build integration

package e2e_test

import (
	"context"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// One column rule over every column of the row, so each masked cell is the
// relay's work and never a detector's judgement.
const postgresMaskingConfig = `
log_level: info

audit:
  file: "-"
  memory_buffer: 64

listeners:
  - name: appdb
    protocol: postgres
    listen: {{listen}}
    upstream: {{upstream}}
    mask:
      rules:
        - {name: customer-columns, columns: [email, born, seen, uid, cpf, balance, ip, active], strategy: redact}
`

const maskedCustomerQuery = "SELECT id, email, born, seen, uid, cpf, balance, ip, active FROM customers_typed ORDER BY id"

type maskedCustomer struct {
	id      int32
	email   string
	born    pgtype.Date
	seen    pgtype.Timestamp
	uid     pgtype.UUID
	cpf     pgtype.Int8
	balance pgtype.Numeric
	ip      netip.Prefix
	active  pgtype.Bool
}

// assertPlaceholders fails unless c holds the value each column type gets
// when it is masked, and the columns the rule does not name are intact.
func assertPlaceholders(t *testing.T, c maskedCustomer) {
	t.Helper()
	if c.id != 1 {
		t.Errorf("id = %d, want 1: the rule does not name it", c.id)
	}
	if strings.Contains(c.email, "@example.com") || c.email == "" {
		t.Errorf("email = %q, want the masked text", c.email)
	}
	if !c.born.Valid || !c.born.Time.Equal(time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("born = %+v, want 1970-01-01", c.born)
	}
	if !c.seen.Valid || !c.seen.Time.Equal(time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("seen = %+v, want 1970-01-01 00:00:00", c.seen)
	}
	if !c.uid.Valid || c.uid.Bytes != [16]byte{} {
		t.Errorf("uid = %+v, want the nil UUID", c.uid)
	}
	if !c.cpf.Valid || c.cpf.Int64 != 0 {
		t.Errorf("cpf = %+v, want 0", c.cpf)
	}
	if !c.balance.Valid || c.balance.Int == nil || c.balance.Int.Sign() != 0 {
		t.Errorf("balance = %+v, want 0", c.balance)
	}
	if c.ip != netip.MustParsePrefix("0.0.0.0/32") {
		t.Errorf("ip = %v, want 0.0.0.0", c.ip)
	}
	if c.active.Valid {
		t.Errorf("active = %+v, want NULL: bool has no placeholder", c.active)
	}
}

// A masked value is text. A client that parses each column by its type must
// still get a value of that type: before ENG-1233 the relay wrote the masked
// text into the date, uuid and numeric columns and pgx failed to scan the row.
func TestPostgresMaskedTypedColumnsStayReadable(t *testing.T) {
	pgAddr := startPostgres(t)
	direct := pgConnect(t, pgAddr)
	for _, stmt := range []string{
		`CREATE TABLE customers_typed (id int4 PRIMARY KEY, email text, born date, seen timestamp,
			uid uuid, cpf int8, balance numeric, ip inet, active bool)`,
		`INSERT INTO customers_typed VALUES (1, 'ada@example.com', '1985-05-22', '2025-05-22 13:42:15',
			'a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11', 12345678909, 1234.50, '192.168.10.20', true)`,
	} {
		if err := pgExec(t, direct, stmt); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	s := startSidecar(t, pgAddr, postgresMaskingConfig)

	scan := func(t *testing.T, rows pgx.Rows) maskedCustomer {
		t.Helper()
		defer rows.Close()
		if !rows.Next() {
			t.Fatalf("no row: %v", rows.Err())
		}
		var c maskedCustomer
		if err := rows.Scan(&c.id, &c.email, &c.born, &c.seen, &c.uid, &c.cpf, &c.balance, &c.ip, &c.active); err != nil {
			t.Fatalf("the client cannot read the masked row: %v", err)
		}
		return c
	}

	// psql and psycopg2 send a simple Query: text results.
	t.Run("simple query, text format", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), stmtTimeout)
		defer cancel()
		rows, err := pgConnect(t, s.addr).Query(ctx, maskedCustomerQuery, pgx.QueryExecModeSimpleProtocol)
		if err != nil {
			t.Fatalf("query: %v", err)
		}
		assertPlaceholders(t, scan(t, rows))
	})

	// pgjdbc (DBeaver), libpq and node-postgres send Parse, Bind, Describe of
	// the portal and Execute in one cycle: the rows follow a RowDescription
	// that carries the format of each column.
	t.Run("extended query with a portal Describe", func(t *testing.T) {
		conn := pgConnect(t, s.addr).PgConn()
		m := pgtype.NewMap()
		for name, format := range map[string]int16{"text": pgtype.TextFormatCode, "binary": pgtype.BinaryFormatCode} {
			t.Run(name+" format", func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), stmtTimeout)
				defer cancel()
				res := conn.ExecParams(ctx, maskedCustomerQuery, nil, nil, nil, []int16{format}).Read()
				if res.Err != nil {
					t.Fatalf("query: %v", res.Err)
				}
				if len(res.Rows) != 1 {
					t.Fatalf("got %d rows, want 1", len(res.Rows))
				}
				var c maskedCustomer
				dst := []any{&c.id, &c.email, &c.born, &c.seen, &c.uid, &c.cpf, &c.balance, &c.ip, &c.active}
				for i, fd := range res.FieldDescriptions {
					if fd.Format != format {
						t.Fatalf("column %s came in format %d, want %d", fd.Name, fd.Format, format)
					}
					if err := m.Scan(fd.DataTypeOID, fd.Format, res.Rows[0][i], dst[i]); err != nil {
						t.Fatalf("the client cannot read the masked column %s (% x): %v", fd.Name, res.Rows[0][i], err)
					}
				}
				assertPlaceholders(t, c)
			})
		}
	})

	s.waitForAudit(t, "a masked response", func(ev auditEvent) bool {
		return ev.Kind == "masked" && ev.Count > 0
	})
}
