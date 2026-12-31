package sql

import (
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/filegator/filegator/internal/auth"
	"github.com/filegator/filegator/internal/auth/jsonfile"
	"github.com/filegator/filegator/internal/config"
)

// fakeDriver is a database/sql driver that answers the handful of queries this
// provider issues, so the provider can be tested without a database server.
type fakeDriver struct {
	mu      sync.Mutex
	queries []string
	args    [][]driver.Value
	// rows is keyed by the driver's identity rule: exact for PostgreSQL,
	// lower-cased for MySQL's case-insensitive collation.
	rows          map[string][]row
	caseSensitive bool
	addErr        error
	// mfaColumns simulates whether the optional totp columns exist.
	mfaColumns bool
}

// key maps a username to the fake table's key the way the dialect compares it.
func (d *fakeDriver) key(username string) string {
	if d.caseSensitive {
		return username
	}
	return strings.ToLower(username)
}

type row struct {
	username, name, role, perms, homedir, password string
	totpSecret                                     string
	totpEnabled                                    bool
	totpLastStep                                   int64
}

var fakeDrivers sync.Map
var fakeDriverSeq atomic.Int64

func (d *fakeDriver) Open(name string) (driver.Conn, error) { return &fakeConn{d: d}, nil }

type fakeConn struct{ d *fakeDriver }

func (c *fakeConn) Prepare(query string) (driver.Stmt, error) {
	c.d.mu.Lock()
	c.d.queries = append(c.d.queries, query)
	c.d.mu.Unlock()
	return &fakeStmt{d: c.d, query: query}, nil
}
func (c *fakeConn) Close() error              { return nil }
func (c *fakeConn) Begin() (driver.Tx, error) { return nil, errors.New("no transactions") }

type fakeStmt struct {
	d     *fakeDriver
	query string
}

func (s *fakeStmt) Close() error  { return nil }
func (s *fakeStmt) NumInput() int { return -1 }

func (s *fakeStmt) Exec(args []driver.Value) (driver.Result, error) {
	s.d.mu.Lock()
	defer s.d.mu.Unlock()
	s.d.args = append(s.d.args, args)

	q := strings.ToLower(s.query)
	switch {
	case strings.HasPrefix(q, "insert"):
		if len(args) >= 6 {
			uname := args[0].(string)
			if _, exists := s.d.rows[s.d.key(uname)]; exists {
				return nil, errors.New("duplicate key")
			}
			s.d.rows[s.d.key(uname)] = []row{{
				username: uname, name: args[1].(string), role: args[2].(string),
				perms: args[3].(string), homedir: args[4].(string), password: args[5].(string),
			}}
		}
		return fakeResult(1), nil
	case strings.HasPrefix(q, "update"):
		if len(args) == 0 {
			return fakeResult(0), nil
		}
		setStart := strings.Index(q, " set ") + len(" set ")
		whereStart := strings.Index(q, " where ")
		setPart := q[setStart:whereStart]
		wherePart := q[whereStart+len(" where "):]

		// Find the row by the username condition, then check the rest.
		var existing []row
		var key string
		type cond struct {
			col, op, literal string
			hasArg           bool
		}
		var conds []cond
		for _, raw := range strings.Split(wherePart, " and ") {
			raw = strings.TrimSpace(raw)
			op := "="
			if i := strings.Index(raw, "<"); i > 0 {
				op = "<"
			}
			parts := strings.SplitN(raw, op, 2)
			c := cond{col: strings.TrimSpace(parts[0]), op: op, literal: strings.TrimSpace(parts[1])}
			c.hasArg = strings.Contains(c.literal, "?") || strings.Contains(c.literal, "$")
			conds = append(conds, c)
		}
		ai := 0
		// SET assignments consume arguments first.
		type assign struct {
			col, literal string
			hasArg       bool
		}
		var assigns []assign
		for _, raw := range strings.Split(setPart, ",") {
			parts := strings.SplitN(raw, "=", 2)
			a := assign{col: strings.TrimSpace(parts[0]), literal: strings.TrimSpace(parts[1])}
			a.hasArg = strings.Contains(a.literal, "?") || strings.Contains(a.literal, "$")
			assigns = append(assigns, a)
			if a.hasArg {
				ai++
			}
		}
		whereArgs := args[ai:]
		wi := 0
		for _, c := range conds {
			var val string
			if c.hasArg {
				if wi >= len(whereArgs) {
					return fakeResult(0), nil
				}
				val = fmt.Sprint(whereArgs[wi])
				wi++
			} else {
				val = c.literal
			}
			if c.col == "username" && c.op == "=" {
				key = s.d.key(val)
				rows, ok := s.d.rows[key]
				if !ok {
					return fakeResult(0), nil
				}
				existing = rows
				break
			}
		}
		if existing == nil {
			return fakeResult(0), nil
		}
		cur := existing[0]
		// Evaluate the remaining conditions against the current row.
		wi = 0
		for _, c := range conds {
			var val string
			if c.col == "username" && c.op == "=" {
				if c.hasArg {
					wi++
				}
				continue
			}
			if c.hasArg {
				if wi >= len(whereArgs) {
					return fakeResult(0), nil
				}
				val = fmt.Sprint(whereArgs[wi])
				wi++
			} else {
				val = c.literal
			}
			switch c.col {
			case "password":
				if cur.password != val {
					return fakeResult(0), nil
				}
			case "totp_secret":
				if cur.totpSecret != val {
					return fakeResult(0), nil
				}
			case "totp_enabled":
				want := val == "true" || val == "1"
				if cur.totpEnabled != want {
					return fakeResult(0), nil
				}
			case "totp_last_step":
				got := cur.totpLastStep
				if c.op == "<" {
					var want int64
					fmt.Sscan(val, &want)
					if !(got < want) {
						return fakeResult(0), nil
					}
				}
			}
		}
		// Apply the SET assignments in order.
		si := 0
		for _, a := range assigns {
			val := a.literal
			if a.hasArg {
				val = fmt.Sprint(args[si])
				si++
			}
			switch a.col {
			case "username":
				cur.username = val
			case "name":
				cur.name = val
			case "role":
				cur.role = val
			case "permissions":
				cur.perms = val
			case "homedir":
				cur.homedir = val
			case "password":
				cur.password = val
			case "totp_secret":
				if val == "''" {
					val = ""
				}
				cur.totpSecret = val
			case "totp_enabled":
				cur.totpEnabled = val == "true" || val == "1"
			case "totp_last_step":
				cur.totpLastStep = 0
				fmt.Sscan(val, &cur.totpLastStep)
			}
		}
		delete(s.d.rows, key)
		s.d.rows[s.d.key(cur.username)] = []row{cur}
		return fakeResult(1), nil
	case strings.HasPrefix(q, "delete"):
		if len(args) > 0 {
			key := s.d.key(args[0].(string))
			if _, ok := s.d.rows[key]; !ok {
				return fakeResult(0), nil
			}
			delete(s.d.rows, key)
		}
		return fakeResult(1), nil
	}
	return fakeResult(0), nil
}

// setColumns extracts the column names from a SET clause.
func setColumns(setPart string) []string {
	var cols []string
	for _, part := range strings.Split(setPart, ",") {
		part = strings.TrimSpace(part)
		if i := strings.Index(part, "="); i > 0 {
			cols = append(cols, strings.TrimSpace(part[:i]))
		}
	}
	return cols
}

func (s *fakeStmt) Query(args []driver.Value) (driver.Rows, error) {
	s.d.mu.Lock()
	defer s.d.mu.Unlock()
	s.d.args = append(s.d.args, args)

	q := strings.ToLower(s.query)
	withMFA := strings.Contains(q, "totp_secret")
	if withMFA && !s.d.mfaColumns {
		return nil, errors.New("Unknown column 'totp_secret' in 'field list'")
	}
	if strings.Contains(q, "where 1 = 0") {
		return &fakeRows{}, nil
	}
	if strings.Contains(q, "where username") && len(args) > 0 {
		key := s.d.key(fmt.Sprint(args[0]))
		rows, ok := s.d.rows[key]
		if !ok {
			return &fakeRows{withMFA: withMFA}, nil
		}
		return &fakeRows{rows: rows, withMFA: withMFA}, nil
	}
	// Full listing.
	var all []row
	for _, rs := range s.d.rows {
		all = append(all, rs...)
	}
	return &fakeRows{rows: all, withMFA: withMFA}, nil
}

type fakeResult int64

func (r fakeResult) LastInsertId() (int64, error) { return 0, nil }
func (r fakeResult) RowsAffected() (int64, error) { return int64(r), nil }

type fakeRows struct {
	rows    []row
	pos     int
	withMFA bool
}

func (r *fakeRows) Columns() []string {
	if r.withMFA {
		return []string{"username", "name", "role", "permissions", "homedir", "password", "totp_secret", "totp_enabled", "totp_last_step"}
	}
	return []string{"username", "name", "role", "permissions", "homedir", "password"}
}
func (r *fakeRows) Close() error { return nil }
func (r *fakeRows) Next(dest []driver.Value) error {
	if r.pos >= len(r.rows) {
		return io.EOF
	}
	cur := r.rows[r.pos]
	r.pos++
	dest[0] = cur.username
	dest[1] = cur.name
	dest[2] = cur.role
	dest[3] = cur.perms
	dest[4] = cur.homedir
	dest[5] = cur.password
	if r.withMFA && len(dest) >= 9 {
		dest[6] = cur.totpSecret
		dest[7] = cur.totpEnabled
		dest[8] = cur.totpLastStep
	}
	return nil
}

// newFakeProvider builds a provider backed by the fake driver.
func newFakeProvider(t *testing.T, dialect Dialect, seed map[string]row) (*Provider, *fakeDriver) {
	return newFakeProviderColumns(t, dialect, seed, true)
}

func newFakeProviderColumns(t *testing.T, dialect Dialect, seed map[string]row, mfa bool) (*Provider, *fakeDriver) {
	t.Helper()

	d := &fakeDriver{caseSensitive: dialect.Name == "postgres", rows: map[string][]row{}, mfaColumns: mfa}
	for k, v := range seed {
		d.rows[d.key(k)] = []row{v}
	}

	// A counter keeps names unique under -count=N, where the same test name
	// runs more than once and sql.Register panics on a duplicate driver.
	name := fmt.Sprintf("fake-%s-%d-%s", dialect.Name, fakeDriverSeq.Add(1), t.Name())
	name = strings.ReplaceAll(name, "/", "_")
	sql.Register(name, d)

	db, err := sql.Open(name, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })

	p := &Provider{
		db:       db,
		dialect:  dialect,
		table:    "users",
		timeout:  time.Second,
		ttl:      DefaultTTL,
		describe: dialect.Name + ":users",
		cache:    make(map[string]cacheEntry),
		mfa:      mfa,
	}
	return p, d
}

func hashFor(t *testing.T, password string) string {
	t.Helper()
	h, err := jsonfileHash(password)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// jsonfileHash hashes a password the way the provider does.
func jsonfileHash(password string) (string, error) {
	return jsonfile.HashPassword(password)
}

func TestDialectPlaceholders(t *testing.T) {
	if got := MySQL.Placeholder(1); got != "?" {
		t.Errorf("mysql placeholder = %q", got)
	}
	if got := Postgres.Placeholder(3); got != "$3" {
		t.Errorf("postgres placeholder = %q", got)
	}
	if got := MySQL.Quote("users"); got != "`users`" {
		t.Errorf("mysql quote = %q", got)
	}
	if got := Postgres.Quote("users"); got != `"users"` {
		t.Errorf("postgres quote = %q", got)
	}
}

func TestDialectDrivers(t *testing.T) {
	if MySQL.Driver != "mysql" {
		t.Errorf("mysql driver = %q", MySQL.Driver)
	}
	if Postgres.Driver != "pgx" {
		t.Errorf("postgres driver = %q", Postgres.Driver)
	}
}

func TestPostgresUpdateUsesNumberedPlaceholders(t *testing.T) {
	p, d := newFakeProvider(t, Postgres, map[string]row{
		"alice": {username: "alice", name: "Alice", role: "user", perms: "read", homedir: "/", password: "x"},
	})

	u := &auth.User{Username: "alice", Name: "Alice 2", Role: auth.RoleUser, HomeDir: "/a", Permissions: []auth.Permission{auth.PermRead}}
	if _, err := p.Update("alice", u, ""); err != nil {
		t.Fatalf("Update: %v", err)
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	found := false
	for _, q := range d.queries {
		if strings.HasPrefix(strings.ToLower(q), "update") {
			found = true
			if !strings.Contains(q, "$1") || !strings.Contains(q, "$5") {
				t.Errorf("postgres update is not numbered: %s", q)
			}
			if strings.Contains(q, "$0") {
				t.Errorf("placeholder numbering starts at 0: %s", q)
			}
		}
	}
	if !found {
		t.Fatal("no update query issued")
	}
}

func TestMySQLUpdateUsesQuestionMarks(t *testing.T) {
	p, d := newFakeProvider(t, MySQL, map[string]row{
		"alice": {username: "alice", name: "Alice", role: "user", perms: "read", homedir: "/", password: "x"},
	})
	u := &auth.User{Username: "alice", Name: "A", Role: auth.RoleUser, HomeDir: "/", Permissions: []auth.Permission{auth.PermRead}}
	if _, err := p.Update("alice", u, ""); err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, q := range d.queries {
		if strings.HasPrefix(strings.ToLower(q), "update") && !strings.Contains(q, "?") {
			t.Errorf("mysql update lacks '?': %s", q)
		}
	}
}

func TestUpdateRenamesUser(t *testing.T) {
	p, d := newFakeProvider(t, Postgres, map[string]row{
		"alice": {username: "alice", name: "Alice", role: "user", perms: "read", homedir: "/", password: "x"},
	})

	u := &auth.User{Username: "alicia", Name: "Alice", Role: auth.RoleUser, HomeDir: "/", Permissions: []auth.Permission{auth.PermRead}}
	if _, err := p.Update("alice", u, ""); err != nil {
		t.Fatalf("Update: %v", err)
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	if _, ok := d.rows["alicia"]; !ok {
		t.Error("renamed user missing")
	}
	if _, ok := d.rows["alice"]; ok {
		t.Error("old username still present")
	}
}

func TestUpdateRenameCollision(t *testing.T) {
	p, _ := newFakeProvider(t, Postgres, map[string]row{
		"alice": {username: "alice", name: "A", role: "user", perms: "read", homedir: "/", password: "x"},
		"bob":   {username: "bob", name: "B", role: "user", perms: "read", homedir: "/", password: "x"},
	})
	u := &auth.User{Username: "bob", Name: "A", Role: auth.RoleUser, HomeDir: "/", Permissions: []auth.Permission{auth.PermRead}}
	if _, err := p.Update("alice", u, ""); !errors.Is(err, auth.ErrUsernameTaken) {
		t.Fatalf("got %v, want ErrUsernameTaken", err)
	}
}

func TestUpdateUnknownUser(t *testing.T) {
	p, _ := newFakeProvider(t, Postgres, nil)
	u := &auth.User{Username: "ghost", Name: "G", Role: auth.RoleUser, HomeDir: "/"}
	if _, err := p.Update("ghost", u, ""); !errors.Is(err, auth.ErrUserNotFound) {
		t.Fatalf("got %v", err)
	}
}

func TestCacheKeepsUsernameCaseSeparate(t *testing.T) {
	p, _ := newFakeProvider(t, Postgres, map[string]row{
		"admin": {
			username: "admin", name: "Admin", role: "admin",
			perms: "read", homedir: "/", password: hashFor(t, "secret"),
		},
	})

	// Warm a positive entry for the real, lower-case account.
	if _, err := p.Find("admin"); err != nil {
		t.Fatalf("Find(admin): %v", err)
	}
	// The cache must not answer a differently-cased name from that entry.
	if _, err := p.Find("ADMIN"); !errors.Is(err, auth.ErrUserNotFound) {
		t.Fatalf("Find(ADMIN) = %v, want ErrUserNotFound", err)
	}
	// A negative entry for ADMIN must not hide the real account, and the real
	// password must still work.
	if _, err := p.Find("admin"); err != nil {
		t.Errorf("Find(admin) after negative ADMIN cache: %v", err)
	}
	if _, err := p.Authenticate("admin", "secret"); err != nil {
		t.Errorf("Authenticate(admin): %v", err)
	}
}

func TestSetPasswordLeavesAccountFieldsAlone(t *testing.T) {
	oldHash := hashFor(t, "oldpass")
	p, d := newFakeProvider(t, MySQL, map[string]row{
		"alice": {username: "alice", name: "Alice", role: "admin", perms: "read|write", homedir: "/", password: oldHash},
	})
	if _, err := p.SetPassword("alice", "newpassword"); err != nil {
		t.Fatalf("SetPassword: %v", err)
	}
	u, err := p.Find("alice")
	if err != nil {
		t.Fatal(err)
	}
	if u.Role != auth.RoleAdmin || u.HomeDir != "/" {
		t.Errorf("account fields changed: %+v", u)
	}
	if got := auth.EncodePermissions(u.Permissions); got != "read|write" {
		t.Errorf("permissions = %q", got)
	}
	if _, err := p.Authenticate("alice", "newpassword"); err != nil {
		t.Errorf("new password rejected: %v", err)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, q := range d.queries {
		if strings.HasPrefix(strings.ToLower(q), "update") && strings.Contains(strings.ToLower(q), "role") {
			t.Errorf("SetPassword wrote account fields: %s", q)
		}
	}
}

func TestChangePasswordLeavesAccountFieldsAlone(t *testing.T) {
	oldHash := hashFor(t, "oldpass")
	p, _ := newFakeProvider(t, Postgres, map[string]row{
		"alice": {username: "alice", name: "Alice", role: "user", perms: "read", homedir: "/alice", password: oldHash},
	})
	updated, err := p.ChangePassword("alice", "oldpass", "newpassword")
	if err != nil {
		t.Fatalf("ChangePassword: %v", err)
	}
	if updated.Role != auth.RoleUser || updated.HomeDir != "/alice" {
		t.Errorf("account fields changed: %+v", updated)
	}
	if got := auth.EncodePermissions(updated.Permissions); got != "read" {
		t.Errorf("permissions = %q", got)
	}
	if _, err := p.Authenticate("alice", "newpassword"); err != nil {
		t.Errorf("new password rejected: %v", err)
	}
	if _, err := p.Authenticate("alice", "oldpass"); !errors.Is(err, auth.ErrInvalidPassword) {
		t.Errorf("old password still accepted: %v", err)
	}
}

func TestChangePasswordRejectsConcurrentReset(t *testing.T) {
	oldHash := hashFor(t, "oldpass")
	resetHash := hashFor(t, "resetpass")
	p, d := newFakeProvider(t, MySQL, map[string]row{
		"alice": {username: "alice", name: "Alice", role: "user", perms: "read", homedir: "/alice", password: oldHash},
	})
	// Warm the cache so the provider verifies the old hash, then change the
	// stored hash behind its back to model an administrator reset landing
	// between verification and the UPDATE.
	if _, err := p.Find("alice"); err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	d.rows["alice"][0].password = resetHash
	d.mu.Unlock()

	if _, err := p.ChangePassword("alice", "oldpass", "attackerpass"); !errors.Is(err, auth.ErrInvalidPassword) {
		t.Fatalf("got %v, want ErrInvalidPassword", err)
	}
	d.mu.Lock()
	got := d.rows["alice"][0].password
	d.mu.Unlock()
	if got != resetHash {
		t.Error("concurrent administrator reset was overwritten")
	}
}

func TestSetPasswordValidation(t *testing.T) {
	p, _ := newFakeProvider(t, MySQL, nil)
	if _, err := p.SetPassword("ghost", "newpassword"); !errors.Is(err, auth.ErrUserNotFound) {
		t.Errorf("unknown user: got %v", err)
	}
	if _, err := p.SetPassword("alice", ""); !errors.Is(err, auth.ErrInvalidPassword) {
		t.Errorf("empty password: got %v", err)
	}
	if _, err := p.ChangePassword("ghost", "old", "new"); !errors.Is(err, auth.ErrUserNotFound) {
		t.Errorf("unknown user: got %v", err)
	}
}

func TestDeleteUser(t *testing.T) {
	p, d := newFakeProvider(t, MySQL, map[string]row{
		"alice": {username: "alice", name: "A", role: "user", perms: "read", homedir: "/", password: "x"},
	})
	if err := p.Delete("alice"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	d.mu.Lock()
	remaining := len(d.rows)
	d.mu.Unlock()
	if remaining != 0 {
		t.Errorf("%d rows left", remaining)
	}
	if err := p.Delete("alice"); !errors.Is(err, auth.ErrUserNotFound) {
		t.Errorf("second delete: got %v", err)
	}
}

func TestValidateUser(t *testing.T) {
	cases := map[string]*auth.User{
		"empty username": {Username: "", Role: auth.RoleUser},
		"bad role":       {Username: "a", Role: "root"},
		"bad perm":       {Username: "a", Role: auth.RoleUser, Permissions: []auth.Permission{"teleport"}},
	}
	for name, u := range cases {
		if err := validateUser(u); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := validateUser(&auth.User{Username: "a", Role: auth.RoleUser}); err != nil {
		t.Errorf("valid user rejected: %v", err)
	}
}

func TestNormaliseHome(t *testing.T) {
	if got := normaliseHome(""); got != "/" {
		t.Errorf("got %q", got)
	}
	if got := normaliseHome("/x"); got != "/x" {
		t.Errorf("got %q", got)
	}
}

func TestSetColumnsParsing(t *testing.T) {
	cols := setColumns("username = $1, name = $2, role = $3")
	want := []string{"username", "name", "role"}
	if len(cols) != len(want) {
		t.Fatalf("got %v", cols)
	}
	for i := range want {
		if cols[i] != want[i] {
			t.Errorf("cols[%d] = %q", i, cols[i])
		}
	}
}

func TestCapabilities(t *testing.T) {
	p, _ := newFakeProvider(t, MySQL, nil)
	caps := p.Capabilities()
	if !caps.ManageUsers || !caps.ChangePassword {
		t.Errorf("caps = %+v", caps)
	}
	if !p.Writable() {
		t.Error("sql provider should be writable")
	}
}

func TestSessionFingerprintChangesWithRole(t *testing.T) {
	p, _ := newFakeProvider(t, MySQL, nil)
	a := &auth.User{Username: "x", Role: auth.RoleUser, HomeDir: "/"}
	b := &auth.User{Username: "x", Role: auth.RoleAdmin, HomeDir: "/"}
	if p.SessionFingerprint(a) == p.SessionFingerprint(b) {
		t.Error("fingerprint must change with the role")
	}
}

func TestNewRejectsEmptyDSN(t *testing.T) {
	if _, err := New(config.SQL{}, MySQL); err == nil {
		t.Fatal("empty DSN accepted")
	}
}

// Ensure the driver imports register the real drivers, so a typo in a driver
// name fails here rather than at runtime.
func TestRealDriversRegistered(t *testing.T) {
	for _, name := range []string{"mysql", "pgx"} {
		found := false
		for _, d := range sql.Drivers() {
			if d == name {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("driver %q is not registered (registered: %v)", name, sql.Drivers())
		}
	}
}
