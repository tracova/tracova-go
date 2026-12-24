// Package tracovasql times database/sql queries as spans of the request or
// job they belong to.
package tracovasql

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"regexp"
	"strings"

	"github.com/tracova/tracova-go"
)

// Open is sql.Open with timed queries. Pass the request's context to
// QueryContext, ExecContext and the others; without a span in it nothing is
// recorded.
//
//	db, err := tracovasql.Open("pgx", os.Getenv("DATABASE_URL"))
func Open(driverName, dsn string) (*sql.DB, error) {
	plain, err := sql.Open(driverName, dsn) // connects to nothing yet
	if err != nil {
		return nil, err
	}
	d := plain.Driver()
	_ = plain.Close()
	var c driver.Connector = dsnConnector{dsn, d}
	if dc, ok := d.(driver.DriverContext); ok {
		if c, err = dc.OpenConnector(dsn); err != nil {
			return nil, err
		}
	}
	return OpenDB(c, driverName), nil
}

// OpenDB is sql.OpenDB with timed queries. system names the database, e.g.
// "postgresql"; drivers' usual names are understood too.
func OpenDB(c driver.Connector, system string) *sql.DB {
	return sql.OpenDB(connector{c, systemOf(system)})
}

func systemOf(name string) string {
	switch name {
	case "pgx", "postgres", "pq", "cloudsqlpostgres":
		return "postgresql"
	case "sqlite3":
		return "sqlite"
	case "sqlserver", "azuresql":
		return "mssql"
	}
	return name
}

type dsnConnector struct {
	dsn string
	d   driver.Driver
}

func (c dsnConnector) Connect(context.Context) (driver.Conn, error) { return c.d.Open(c.dsn) }
func (c dsnConnector) Driver() driver.Driver                        { return c.d }

type connector struct {
	driver.Connector
	system string
}

func (c connector) Connect(ctx context.Context) (driver.Conn, error) {
	n, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &conn{n, c.system}, nil
}

// span starts one below the span of ctx; without one it returns nil, which
// records nothing: a query of its own is not worth a transaction.
func span(ctx context.Context, system, query string) (context.Context, *tracova.Span) {
	if tracova.SpanFromContext(ctx) == nil {
		return ctx, nil
	}
	ctx, s := tracova.StartSpan(ctx, "db", describe(system, query))
	s.SetData("db.system.name", system)
	return ctx, s
}

func finish(s *tracova.Span, err error) {
	switch {
	case errors.Is(err, context.Canceled):
		s.SetStatus(tracova.StatusCancelled)
	case !errors.Is(err, sql.ErrNoRows):
		s.SetError(err)
	}
	s.End()
}

const maxQuery = 2000

// Text and numbers in a query may be personal data, and would keep equal
// queries apart. Placeholders ($1, :id) and names with digits (t1) stay.
// Databases differ in what ends a text: in MySQL a backslash escapes and
// double quotes hold text as well.
var (
	literals      = regexp.MustCompile(`(?s)[eE]'(?:[^'\\]|''|\\.)*'?|'(?:[^']|'')*'?|` + others)
	mysqlLiterals = regexp.MustCompile(`(?s)'(?:[^'\\]|''|\\.)*'?|"(?:[^"\\]|""|\\.)*"?|#[^\n]*|` + others)
	number        = regexp.MustCompile(`^(?:\d[\d_]*|0[xX][0-9a-fA-F]+|\d+[eE]\d+)$`)
	list          = regexp.MustCompile(`\?(?:\s*,\s*\?)+`)
)

// Dollar-quoted text, comments, words.
const others = `\$(?:[A-Za-z_]\w*)?\$.*\$|--[^\n]*|/\*.*?(?:\*/|\z)|[$:@\w]*\w`

// describe is the query without its values, on one line.
func describe(system, query string) string {
	if len(query) > 4*maxQuery {
		// Cutting may open a text; the pattern reads one to the end.
		query = query[:4*maxQuery]
	}
	pattern := literals
	if system == "mysql" || system == "mariadb" {
		pattern = mysqlLiterals
	}
	query = pattern.ReplaceAllStringFunc(query, func(m string) string {
		switch {
		case strings.HasPrefix(m, "--"), strings.HasPrefix(m, "/*"), m[0] == '#':
			return " "
		case strings.ContainsAny(m, `'"`), len(m) > 1 && m[0] == '$' && m[len(m)-1] == '$', number.MatchString(m):
			return "?"
		}
		return m
	})
	query = list.ReplaceAllString(strings.Join(strings.Fields(query), " "), "?")
	if len(query) > maxQuery {
		query = strings.ToValidUTF8(query[:maxQuery], "") + "…"
	}
	return query
}
