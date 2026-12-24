package tracovasql

import (
	"compress/gzip"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tracova/tracova-go"
)

var errQuery = errors.New("syntax error")

type rows struct{ left int }

func (*rows) Columns() []string { return []string{"n"} }
func (*rows) Close() error      { return nil }
func (r *rows) Next(d []driver.Value) error {
	if r.left--; r.left < 0 {
		return io.EOF
	}
	d[0] = int64(7)
	return nil
}

// oldDriver has only what the first version of database/sql asked for.
type oldDriver struct{}
type oldConn struct{}
type oldStmt struct{ query string }

func (oldDriver) Open(string) (driver.Conn, error)         { return oldConn{}, nil }
func (oldConn) Prepare(q string) (driver.Stmt, error)      { return oldStmt{q}, nil }
func (oldConn) Close() error                               { return nil }
func (oldConn) Begin() (driver.Tx, error)                  { return oldTx{}, nil }
func (oldStmt) Close() error                               { return nil }
func (oldStmt) NumInput() int                              { return -1 }
func (oldStmt) Exec([]driver.Value) (driver.Result, error) { return driver.RowsAffected(1), nil }
func (s oldStmt) Query([]driver.Value) (driver.Rows, error) {
	if strings.HasPrefix(s.query, "BAD") {
		return nil, errQuery
	}
	return &rows{1}, nil
}

type oldTx struct{}

func (oldTx) Commit() error   { return nil }
func (oldTx) Rollback() error { return nil }

// newDriver answers queries without preparing them.
type newDriver struct{ oldDriver }
type newConn struct{ oldConn }

func (newDriver) Open(string) (driver.Conn, error) { return newConn{}, nil }
func (newConn) QueryContext(ctx context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return oldStmt{q}.Query(nil)
}

func init() {
	sql.Register("old", oldDriver{})
	sql.Register("new", newDriver{})
}

func TestSpans(t *testing.T) {
	var mu sync.Mutex
	var sent strings.Builder
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if zr, err := gzip.NewReader(r.Body); err == nil {
			mu.Lock()
			defer mu.Unlock()
			_, _ = io.Copy(&sent, zr)
		}
	}))
	defer srv.Close()
	one := 1.0
	if err := tracova.Init(tracova.Options{DSN: strings.Replace(srv.URL, "://", "://k@", 1) + "/p", TracesSampleRate: &one}); err != nil {
		t.Fatal(err)
	}
	defer tracova.Close(time.Second)
	for _, name := range []string{"old", "new"} {
		t.Run(name, func(t *testing.T) {
			mu.Lock()
			sent.Reset()
			mu.Unlock()
			db, err := Open(name, "secret-dsn")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			var n int
			if err := db.QueryRow("SELECT 'outside a span'").Scan(&n); err != nil || n != 7 {
				t.Fatal(n, err)
			}
			ctx, root := tracova.StartSpan(context.Background(), "job", "report")
			if err := db.PingContext(ctx); err != nil {
				t.Fatal(err)
			}
			if err := db.QueryRowContext(ctx, "SELECT n FROM t1 WHERE mail = 'ada@example.com' AND id = $1", 4).Scan(&n); err != nil || n != 7 {
				t.Fatal(n, err)
			}
			tx, err := db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tx.ExecContext(ctx, "UPDATE t1 SET n = 5"); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			if _, err := db.QueryContext(ctx, "BAD"); !errors.Is(err, errQuery) {
				t.Fatal(err)
			}
			if _, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true}); err == nil {
				t.Error("a read-only transaction the driver cannot give")
			}
			root.End()
			tracova.Flush(time.Second)
			mu.Lock()
			defer mu.Unlock()
			got := sent.String()
			for want, count := range map[string]int{`"description":"SELECT n FROM t1 WHERE mail = ? AND id = $1"`: 1, `"description":"UPDATE t1 SET n = ?"`: 1,
				`"description":"BAD"`: 1, `"op":"db"`: 3, `"internal_error"`: 1, `"db.system.name":"` + name: 3, "ada@": 0, "outside": 0, "secret-dsn": 0} {
				if n := strings.Count(got, want); n != count {
					t.Errorf("%d times %s in %s", n, want, got)
				}
			}
		})
	}
}

func TestDescribe(t *testing.T) {
	for _, c := range []struct{ system, in, want string }{
		{"postgresql", "SELECT  *\n FROM t2 WHERE a='it''s' AND b=-1.5 -- bob\n AND c=$1", "SELECT * FROM t2 WHERE a=? AND b=-?.? AND c=$1"},
		{"postgresql", `WHERE path = 'C:\' AND name = 'bob'`, "WHERE path = ? AND name = ?"},
		{"postgresql", `WHERE name = E'o\'bob' AND "user" = 'x'`, `WHERE name = ? AND "user" = ?`},
		{"postgresql", "SELECT $$bob$$, $x$bob$x$, 1", "SELECT ?"},
		{"postgresql", "WHERE id IN (1, 2,3) AND u = :user", "WHERE id IN (?) AND u = :user"},
		{"mysql", `WHERE a = "bob" AND b = 'o\'bob' # bob`, "WHERE a = ? AND b = ?"},
		{"postgresql", "INSERT INTO t VALUES ('never closed bob", "INSERT INTO t VALUES (?"},
		{"postgresql", "SELECT 1 /* bob */ + 0xFF", "SELECT ? + ?"},
	} {
		if got := describe(c.system, c.in); got != c.want {
			t.Errorf("%s\n got %s\nwant %s", c.in, got, c.want)
		}
	}
	if got := describe("", strings.Repeat("a, ", 9000)); len(got) > maxQuery+10 {
		t.Errorf("%d bytes", len(got))
	}
}
