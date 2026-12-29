package postgres

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestResultRows(t *testing.T) {
	var p PgResult
	budget := maxQueryBytes
	if !p.add([][]byte{[]byte("a"), nil}, 2, &budget) || !p.add([][]byte{[]byte("b"), []byte("")}, 2, &budget) {
		t.Fatal("rows within the limit must be kept")
	}
	if p.add([][]byte{[]byte("c"), nil}, 2, &budget) || !p.Truncated || len(p.Rows) != 2 {
		t.Fatalf("the third row must mark the result as cut: %+v", p)
	}
	if *p.Rows[0][0] != "a" || p.Rows[0][1] != nil || p.Rows[1][1] == nil || *p.Rows[1][1] != "" {
		t.Fatalf("NULL and an empty string must differ: %+v", p.Rows)
	}
}

func TestCellCut(t *testing.T) {
	got := *cell([]byte(strings.Repeat("я", maxQueryCell)))
	if len(got) > maxQueryCell || !utf8.ValidString(got) || !strings.HasSuffix(got, "я") {
		t.Fatalf("cut value is %d bytes, valid %v", len(got), utf8.ValidString(got))
	}
	if got := *cell([]byte{0xff, 'a'}); !utf8.ValidString(got) {
		t.Fatalf("invalid bytes must not reach JSON: %q", got)
	}
}

func TestRowLimit(t *testing.T) {
	for in, want := range map[int]int{0: defaultQueryRows, -1: defaultQueryRows, 5: 5, maxQueryRows + 1: maxQueryRows} {
		if got := rowLimit(in); got != want {
			t.Fatalf("rowLimit(%d) = %d, want %d", in, got, want)
		}
	}
}

func TestScramVerifier(t *testing.T) {
	got, err := scramSecret("pencil", []byte("salt-of-sixteen!"), 4096)
	if err != nil {
		t.Fatal(err)
	}
	const want = "SCRAM-SHA-256$4096:c2FsdC1vZi1zaXh0ZWVuIQ==$"
	if !strings.HasPrefix(got, want) || strings.Contains(got, "pencil") || strings.Count(got, "$") != 2 || strings.Count(got, ":") != 2 {
		t.Fatalf("got %q", got)
	}
}

func TestResultByteBudget(t *testing.T) {
	var p PgResult
	budget := 2 * maxQueryCell
	big := []byte(strings.Repeat("x", maxQueryCell+1))
	for p.add([][]byte{big}, 1000, &budget) {
	}
	if !p.Truncated || !p.Cut || len(p.Rows) != 2 {
		t.Fatalf("got %d rows, truncated %v, cut %v", len(p.Rows), p.Truncated, p.Cut)
	}
}

func TestReaderCheck(t *testing.T) {
	for _, tc := range []struct {
		st   readerState
		want string
	}{
		{readerState{super: true, version: 180000}, ""},
		{readerState{createRole: true, version: 100000}, ""},
		{readerState{super: true, version: 90600}, "PostgreSQL 10"},
		{readerState{super: true, version: 180000, standby: true}, "standby"},
		{readerState{version: 180000}, "CREATEROLE"},
	} {
		err := tc.st.check("app")
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Fatalf("%+v: %v", tc.st, err)
		}
	}
	for st, want := range map[readerState]string{
		{super: true, expires: "t"}: "NOSUPERUSER",
		{expires: "t"}:              "LOGIN CONNECTION",
	} {
		if got := readerAttrs(st, "v"); !strings.Contains(got, want) || !strings.Contains(got, "VALID UNTIL") {
			t.Fatalf("got %q", got)
		}
	}
}

func TestReaderConnErrors(t *testing.T) {
	for _, tc := range []struct {
		code, kind, want string
		busy             bool
	}{
		{"53300", KindExternal, "at most 5", true},
		{"28000", KindManaged, "apply the access preset", false},
		{"28000", KindExternal, "add one for the panel", false},
	} {
		err := readerConnErr(db.PgInstance{Kind: tc.kind}, fmt.Errorf("connect: %w", &pgconn.PgError{Code: tc.code}), nil)
		if !strings.Contains(err.Error(), tc.want) || errors.Is(err, ErrBusy) != tc.busy {
			t.Fatalf("%s: %v", tc.code, err)
		}
	}
	var ce *ConnError
	if !errors.As(readerConnErr(db.PgInstance{}, errors.New("refused"), nil), &ce) {
		t.Fatal("a network failure stays a connection error")
	}
}

func TestExecErrorBecomesConflict(t *testing.T) {
	var se huma.StatusError
	if !errors.As(apiErr(&ExecError{Msg: "boom"}), &se) || se.GetStatus() != http.StatusConflict {
		t.Fatalf("got %v", apiErr(&ExecError{Msg: "boom"}))
	}
	if !errors.As(apiErr(&SQLError{Msg: "boom"}), &se) || se.GetStatus() != http.StatusBadRequest {
		t.Fatalf("got %v", se)
	}
}

func TestConsolePathKeepsTheCatalogFirst(t *testing.T) {
	for in, want := range map[string]string{
		`"$user", public`:                     `"$user", "public"`,
		`evil, pg_catalog`:                    `"evil"`,
		`App ,  "My ""Schema""",pg_temp`:      `"app", "My ""Schema"""`,
		`"pg_catalog", Pg_Catalog, x`:         `"x"`,
		`""`:                                  `"$user", public`,
		`a b`:                                 `"$user", public`,
		`"open`:                               `"$user", public`,
		``:                                    ``,
		`"a,b", c`:                            `"a,b", "c"`,
		`"x"" ; SET ROLE postgres; --", main`: `"x"" ; SET ROLE postgres; --", "main"`,
		`Äpp, Public`:                         `"Äpp", "public"`,
		strings.Repeat("a", 70):               `"` + strings.Repeat("a", 63) + `"`,
	} {
		if got := consolePath(in); got != want {
			t.Fatalf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestSQLErrorPosition(t *testing.T) {
	syntax := func(pos int32) *pgconn.PgError {
		return &pgconn.PgError{Code: "42601", Message: `syntax error at or near "day"`, Position: pos}
	}
	sql := "select d::date day,\n  (select count(*) from users) reg"
	for _, c := range []struct {
		name string
		err  *pgconn.PgError
		sql  string
		want string
	}{
		{"first line", syntax(16), sql, ` (line 1, column 16)`},
		{"second line", syntax(23), sql, ` (line 2, column 3)`},
		{"end of input", syntax(int32(utf8.RuneCountInString(sql)) + 1), sql, ` (line 2, column 35)`},
		{"first character", syntax(1), sql, ` (line 1, column 1)`},
		{"characters, not bytes", syntax(9), "select 'ё' day", ` (line 1, column 9)`},
		{"no position", syntax(0), sql, ``},
		{"past the end", syntax(500), sql, ``},
		{"internal query", syntax(16), "", ``},
		{"first line again", syntax(16), sql, ` (line 1, column 16)`},
	} {
		if got := errorAt(c.err, c.sql); got != c.want {
			t.Fatalf("%s: %q, want %q", c.name, got, c.want)
		}
		want := c.err.Message + c.want
		if got := querySQLErr(c.err, c.sql).Error(); got != want {
			t.Fatalf("%s: query error %q, want %q", c.name, got, want)
		}
		if got := execErr(c.err, &PgExecResult{}, 30, c.sql, nil).Error(); got != want {
			t.Fatalf("%s: exec error %q, want %q", c.name, got, want)
		}
	}
	denied := &pgconn.PgError{Code: "42501", Message: "permission denied for table secrets", Position: 15}
	if got := querySQLErr(denied, "select * from secrets").Error(); strings.Contains(got, "line") || !strings.Contains(got, "read role") {
		t.Fatalf("permission error: %q", got)
	}
	ran := &PgExecResult{Results: []PgResult{{Tag: "INSERT 0 1"}}}
	if got := execErr(syntax(16), ran, 30, sql, nil).Error(); !strings.Contains(got, "(line 1, column 16); finished before it: INSERT 0 1") {
		t.Fatalf("exec error after a statement: %q", got)
	}
}
