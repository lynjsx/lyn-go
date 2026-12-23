package auth_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/db"
)

func TestPermissionWildcardAndOrMatching(t *testing.T) {
	cases := []struct {
		grant  string
		needed string
		want   bool
	}{
		{"*", "tasks.delete", true},
		{"tasks.*", "tasks.delete", true},
		{"tasks.*", "tasks.sub.export", true},
		{"tasks.*", "billing.view", false},
		{"billing:*", "billing:export", true},
		{"billing:*", "billing.export", false},
		{"tasks.edit", "tasks.edit|tasks.manage", true},
		{"tasks.manage", "tasks.edit|tasks.manage", true},
		{"tasks.view", "tasks.edit|tasks.manage", false},
		{"Tasks.Delete", "tasks.delete", true},
	}
	for _, tc := range cases {
		if got := lyn.MatchPermission(tc.grant, tc.needed); got != tc.want {
			t.Errorf("MatchPermission(%q, %q) = %v, want %v", tc.grant, tc.needed, got, tc.want)
		}
	}
	if !lyn.MatchPermissionList([]string{"catalog.view", "orders.*"}, "orders.refund|billing.admin") {
		t.Fatal("expected MatchPermissionList to match wildcard inside OR expression")
	}
	if lyn.MatchPermissionList([]string{"catalog.view"}, "orders.refund|billing.admin") {
		t.Fatal("expected MatchPermissionList to deny non-matching OR expression")
	}
}

func TestPermissionManagerMemoryRBACCRUDAndEvaluation(t *testing.T) {
	ctx := context.Background()
	mgr := auth.NewManager(nil)
	pm := auth.NewPermissionManager(mgr)

	// Save custom permission
	cp, err := pm.SaveCustomPermission(ctx, "billing.export_invoices", "Export Invoices", "Billing", "Download invoice CSV")
	if err != nil {
		t.Fatalf("SaveCustomPermission: %v", err)
	}
	if cp.Key != "billing.export_invoices" || !cp.IsCustom {
		t.Fatalf("unexpected custom permission: %+v", cp)
	}
	listCustom, err := pm.ListCustomPermissions(ctx)
	if err != nil || len(listCustom) != 1 || listCustom[0].Key != "billing.export_invoices" {
		t.Fatalf("expected 1 custom permission, got %+v (err=%v)", listCustom, err)
	}

	// Create roles
	editorRole, err := pm.CreateRole(ctx, "Catalog Editor", "", "Edit products", []string{"catalog.edit", "catalog.export"})
	if err != nil {
		t.Fatalf("CreateRole editor: %v", err)
	}
	if editorRole.Slug != "catalog_editor" || editorRole.PermissionCount != 2 {
		t.Fatalf("unexpected role: %+v", editorRole)
	}

	auditRole, err := pm.CreateRole(ctx, "Billing Auditor", "billing_auditor", "Read billing", []string{"billing.*"})
	if err != nil {
		t.Fatalf("CreateRole auditor: %v", err)
	}

	// Update role & permissions
	updated, err := pm.UpdateRole(ctx, editorRole.ID, "Catalog Lead", "Lead catalog edits", []string{"catalog.edit", "catalog.publish"}, "catalog_lead")
	if err != nil {
		t.Fatalf("UpdateRole: %v", err)
	}
	if updated.Name != "Catalog Lead" || updated.Slug != "catalog_lead" || len(updated.Permissions) != 2 {
		t.Fatalf("unexpected updated role: %+v", updated)
	}
	if _, err := pm.SetRolePermissions(ctx, editorRole.ID, []string{"catalog.edit", "catalog.publish", "catalog.export"}); err != nil {
		t.Fatalf("SetRolePermissions: %v", err)
	}

	// Create user group and attach roles & members
	grp, err := pm.CreateUserGroup(ctx, "Merchandising", "", "Store catalog team", []int64{editorRole.ID}, []string{"u-2"})
	if err != nil {
		t.Fatalf("CreateUserGroup: %v", err)
	}
	if grp.Slug != "merchandising" || grp.MemberCount != 1 {
		t.Fatalf("unexpected group: %+v", grp)
	}

	// Update group roles and members
	grp2, err := pm.UpdateUserGroup(ctx, grp.ID, "Merchandising & Billing", "Expanded team", []int64{editorRole.ID, auditRole.ID}, []string{"u-2", "u-3"}, "")
	if err != nil {
		t.Fatalf("UpdateUserGroup: %v", err)
	}
	if grp2.MemberCount != 2 || len(grp2.RoleIDs) != 2 {
		t.Fatalf("unexpected updated group: %+v", grp2)
	}

	// Set direct user role for u-4
	if _, err := pm.SetUserRoles(ctx, "u-4", []int64{auditRole.ID}); err != nil {
		t.Fatalf("SetUserRoles: %v", err)
	}

	// Evaluate effective permissions for u-2 (via group)
	user2 := &auth.User{ID: "u-2", Name: "Mia", Email: "mia@example.com", Role: "member"}
	if !pm.Allowed("catalog.publish", user2) {
		t.Fatal("expected u-2 to have catalog.publish via group")
	}
	if !pm.Allowed("billing.export_invoices", user2) {
		t.Fatal("expected u-2 to match billing.* wildcard via group")
	}
	if pm.Allowed("users.delete", user2) {
		t.Fatal("expected u-2 NOT to have users.delete")
	}
	if !pm.AllowedAll([]string{"catalog.edit", "billing.view"}, user2) {
		t.Fatal("expected AllowedAll to pass")
	}
	if pm.AllowedAll([]string{"catalog.edit", "users.delete"}, user2) {
		t.Fatal("expected AllowedAll to fail when one key is missing")
	}

	// InspectUser
	ins, err := pm.InspectUser(ctx, "u-2")
	if err != nil {
		t.Fatalf("InspectUser: %v", err)
	}
	if len(ins.Groups) != 1 || len(ins.Roles) != 2 {
		t.Fatalf("unexpected inspect result: %+v", ins)
	}

	// Direct role on u-4
	user4 := &auth.User{ID: "u-4", Name: "Sam", Role: "member"}
	if !pm.Allowed("billing.refund", user4) {
		t.Fatal("expected u-4 to have billing.* via direct role")
	}
	if pm.Allowed("catalog.edit", user4) {
		t.Fatal("expected u-4 NOT to have catalog.edit")
	}

	// Ad-hoc Grant & Resolver
	pm.Grant([]string{"reports.view"})
	if !pm.Allowed("reports.view", &auth.User{ID: "u-5"}) {
		t.Fatal("expected ad-hoc Grant to allow reports.view")
	}
	pm.ClearGrant()
	pm.SetResolver(func(u *auth.User) []string {
		if u != nil && u.ID == "u-6" {
			return []string{"custom.resolved"}
		}
		return nil
	})
	if !pm.Allowed("custom.resolved", &auth.User{ID: "u-6"}) {
		t.Fatal("expected custom resolver permission to allow custom.resolved")
	}
	pm.SetResolver(nil)

	// Manager.Can delegates to DefaultPermissions
	origDef := auth.DefaultPermissions
	defer func() { auth.DefaultPermissions = origDef }()
	auth.DefaultPermissions = pm
	if !mgr.Can(user2, "catalog.publish") {
		t.Fatal("expected Manager.Can to delegate to DefaultPermissions")
	}

	// Delete group, role, custom permission
	if ok, err := pm.DeleteUserGroup(ctx, grp.ID); err != nil || !ok {
		t.Fatalf("DeleteUserGroup: ok=%v err=%v", ok, err)
	}
	if ok, err := pm.DeleteRole(ctx, editorRole.ID); err != nil || !ok {
		t.Fatalf("DeleteRole: ok=%v err=%v", ok, err)
	}
	if ok, err := pm.DeleteCustomPermission(ctx, "billing.export_invoices"); err != nil || !ok {
		t.Fatalf("DeleteCustomPermission: ok=%v err=%v", ok, err)
	}
	if pm.Allowed("catalog.publish", user2) {
		t.Fatal("expected u-2 to lose catalog.publish after deleting group and role")
	}
}

func TestPermissionDiscoveryScannerLyngAndGo(t *testing.T) {
	dir := t.TempDir()
	uiDir := filepath.Join(dir, "ui")
	if err := os.MkdirAll(uiDir, 0o755); err != nil {
		t.Fatal(err)
	}

	lyngSrc := `package ui

//lyn:permission billing.view label="View Billing" category="Billing"
func BillingPanel() {
	canManage := isAllowed("board.manage")
	_ = canManage
	<section>
		<div permission="tasks.delete">Delete button</div>
		<AnalyticsWidget permission="analytics.view|analytics.admin" />
		{is_allowed("tasks.export") ? <span>Export</span> : nil}
	</section>
}
`
	if err := os.WriteFile(filepath.Join(uiDir, "board.lyng"), []byte(lyngSrc), 0o644); err != nil {
		t.Fatal(err)
	}

	goSrc := `package main
import "github.com/lynjsx/lyn-go/src/auth"
func initPerms() {
	auth.DefinePermission("reports.schedule", "Schedule Reports", "Reports", "Automated email reports")
}
`
	if err := os.WriteFile(filepath.Join(dir, "perms.go"), []byte(goSrc), 0o644); err != nil {
		t.Fatal(err)
	}

	pm := auth.NewPermissionManager(auth.NewManager(nil))
	_, _ = pm.SaveCustomPermission(context.Background(), "audit.download", "Download Audit", "Audit", "Export CSV")

	found := pm.DiscoverInDir(context.Background(), dir)
	byKey := map[string]auth.PermissionObject{}
	for _, p := range found {
		byKey[p.Key] = p
	}

	expected := []string{
		"billing.view",
		"board.manage",
		"tasks.delete",
		"analytics.view",
		"analytics.admin",
		"tasks.export",
		"reports.schedule",
		"audit.download",
	}
	for _, k := range expected {
		if _, ok := byKey[k]; !ok {
			t.Errorf("expected discovered permission %q, got keys: %v", k, keysOf(byKey))
		}
	}
	if byKey["billing.view"].Category != "Billing" {
		t.Errorf("expected billing.view category=Billing, got %q", byKey["billing.view"].Category)
	}
	if byKey["reports.schedule"].Label != "Schedule Reports" {
		t.Errorf("expected reports.schedule label='Schedule Reports', got %q", byKey["reports.schedule"].Label)
	}
	// Verify sources record .lyng file reference
	hasLyngSrc := false
	for _, s := range byKey["tasks.delete"].Sources {
		if strings.HasSuffix(s.File, "board.lyng") && s.Kind == "jsx_tag" {
			hasLyngSrc = true
		}
	}
	if !hasLyngSrc {
		t.Errorf("expected tasks.delete to have jsx_tag source in board.lyng, got %+v", byKey["tasks.delete"].Sources)
	}
}

func TestPermissionHTTPEnforcement(t *testing.T) {
	mgr := auth.NewManager(nil)
	pm := auth.NewPermissionManager(mgr)
	lyn.SetPermissionEvaluator(pm)
	lyn.SetPermissionEnforcer(pm)
	defer func() {
		lyn.SetPermissionEvaluator(auth.DefaultPermissions)
		lyn.SetPermissionEnforcer(auth.DefaultPermissions)
	}()

	role, _ := pm.CreateRole(context.Background(), "Exporter", "exporter", "", []string{"catalog.export"})
	_, _ = pm.CreateUserGroup(context.Background(), "Exports", "exports", "", []int64{role.ID}, []string{"u-ok"})

	perms := []lyn.PermissionMeta{{Key: "catalog.export", Enforce: true}}

	// 1. Guest -> 401
	w1 := httptest.NewRecorder()
	r1 := httptest.NewRequest(http.MethodGet, "/api/export", nil)
	err := lyn.EnforcePermissions(w1, r1, "Export", perms)
	var rpcErr *lyn.RpcError
	if !errors.As(err, &rpcErr) || rpcErr.Status != http.StatusUnauthorized {
		t.Fatalf("expected 401 for guest, got %v", err)
	}

	// 2. Signed-in user without permission -> 403
	deniedUser := &auth.User{ID: "u-no", Name: "Guest User", Role: "member"}
	wLoginNo := httptest.NewRecorder()
	rLoginNo := httptest.NewRequest(http.MethodPost, "/login", nil)
	mgr.Login(wLoginNo, rLoginNo, deniedUser)
	r2 := httptest.NewRequest(http.MethodGet, "/api/export", nil)
	for _, c := range wLoginNo.Result().Cookies() {
		r2.AddCookie(c)
	}
	err = lyn.EnforcePermissions(httptest.NewRecorder(), r2, "Export", perms)
	if !errors.As(err, &rpcErr) || rpcErr.Status != http.StatusForbidden {
		t.Fatalf("expected 403 for denied user, got %v", err)
	}

	// 3. Signed-in user WITH permission -> nil (allowed)
	okUser := &auth.User{ID: "u-ok", Name: "Mia", Role: "member"}
	wLoginOk := httptest.NewRecorder()
	rLoginOk := httptest.NewRequest(http.MethodPost, "/login", nil)
	mgr.Login(wLoginOk, rLoginOk, okUser)
	r3 := httptest.NewRequest(http.MethodGet, "/api/export", nil)
	for _, c := range wLoginOk.Result().Cookies() {
		r3.AddCookie(c)
	}
	if err := lyn.EnforcePermissions(httptest.NewRecorder(), r3, "Export", perms); err != nil {
		t.Fatalf("expected nil for authorized user, got %v", err)
	}
}

// -----------------------------------------------------------------------------
// Pure-stdlib in-memory SQL driver verifying all 7 `lyn_*` RBAC tables & CRUD

type rbacMockDB struct {
	mu              sync.Mutex
	tables          map[string]bool
	nextID          map[string]int64
	rows            map[string][]map[string]any
	created         []string
	failExecSubstr  string
	failQuerySubstr string
	zeroLastID      bool
	immediate       int // transactions that took the write lock first
}

func newRbacMockDB() *rbacMockDB {
	return &rbacMockDB{
		tables: make(map[string]bool),
		nextID: make(map[string]int64),
		rows:   make(map[string][]map[string]any),
	}
}

type rbacSQLDriver struct{}

var (
	rbacSQLMu   sync.Mutex
	rbacSQLReg  = map[string]*rbacMockDB{}
	rbacSQLSeq  int64
	rbacSQLOnce sync.Once
)

func (d *rbacSQLDriver) Open(dsn string) (driver.Conn, error) {
	rbacSQLMu.Lock()
	m := rbacSQLReg[dsn]
	rbacSQLMu.Unlock()
	if m == nil {
		return nil, fmt.Errorf("unknown rbac mock dsn %q", dsn)
	}
	return &rbacSQLConn{db: m}, nil
}

type rbacSQLConn struct{ db *rbacMockDB }

func (c *rbacSQLConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c *rbacSQLConn) Close() error                        { return nil }
func (c *rbacSQLConn) Begin() (driver.Tx, error)           { return &rbacSQLTx{}, nil }

type rbacSQLTx struct{}

func (t *rbacSQLTx) Commit() error   { return nil }
func (t *rbacSQLTx) Rollback() error { return nil }

type rbacSQLResult struct {
	lastID int64
	aff    int64
}

func (r rbacSQLResult) LastInsertId() (int64, error) { return r.lastID, nil }
func (r rbacSQLResult) RowsAffected() (int64, error) { return r.aff, nil }

type rbacSQLRows struct {
	cols []string
	data [][]driver.Value
	idx  int
}

func (r *rbacSQLRows) Columns() []string { return r.cols }
func (r *rbacSQLRows) Close() error      { return nil }
func (r *rbacSQLRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.data) {
		return io.EOF
	}
	copy(dest, r.data[r.idx])
	r.idx++
	return nil
}

func stripIdent(s string) string {
	return strings.Trim(strings.TrimSpace(s), "\"`[]")
}

func (c *rbacSQLConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.db.mu.Lock()
	defer c.db.mu.Unlock()
	q := strings.TrimSpace(query)
	if c.db.failExecSubstr != "" && strings.Contains(q, c.db.failExecSubstr) {
		return nil, fmt.Errorf("injected exec error on %s", c.db.failExecSubstr)
	}
	up := strings.ToUpper(q)
	if up == "BEGIN IMMEDIATE" {
		c.db.immediate++
	}
	vals := make([]any, len(args))
	for i, a := range args {
		vals[i] = a.Value
	}

	if strings.HasPrefix(up, "CREATE TABLE") {
		// CREATE TABLE IF NOT EXISTS "table" (...)
		rest := q[len("CREATE TABLE"):]
		rest = strings.TrimSpace(rest)
		if strings.HasPrefix(strings.ToUpper(rest), "IF NOT EXISTS") {
			rest = strings.TrimSpace(rest[len("IF NOT EXISTS"):])
		}
		if idx := strings.IndexByte(rest, '('); idx > 0 {
			tbl := stripIdent(rest[:idx])
			if !c.db.tables[tbl] {
				c.db.tables[tbl] = true
				c.db.created = append(c.db.created, tbl)
			}
		}
		return rbacSQLResult{aff: 0}, nil
	}

	if strings.HasPrefix(up, "INSERT INTO") {
		rest := strings.TrimSpace(q[len("INSERT INTO"):])
		lp := strings.IndexByte(rest, '(')
		rp := strings.IndexByte(rest, ')')
		tbl := stripIdent(rest[:lp])
		rawCols := strings.Split(rest[lp+1:rp], ",")
		row := map[string]any{}
		for i, rc := range rawCols {
			col := stripIdent(rc)
			if i < len(vals) {
				row[col] = vals[i]
			}
		}
		var newID int64
		if _, hasID := row["id"]; !hasID {
			c.db.nextID[tbl]++
			newID = c.db.nextID[tbl]
			row["id"] = newID
		}
		c.db.rows[tbl] = append(c.db.rows[tbl], row)
		if c.db.zeroLastID {
			return rbacSQLResult{lastID: 0, aff: 1}, nil
		}
		return rbacSQLResult{lastID: newID, aff: 1}, nil
	}

	if strings.HasPrefix(up, "UPDATE ") {
		rest := strings.TrimSpace(q[len("UPDATE "):])
		setIdx := strings.Index(strings.ToUpper(rest), " SET ")
		tbl := stripIdent(rest[:setIdx])
		afterSet := rest[setIdx+5:]
		whereIdx := strings.Index(strings.ToUpper(afterSet), " WHERE ")
		setPart := afterSet[:whereIdx]
		wherePart := strings.TrimSpace(afterSet[whereIdx+7:])
		setClauses := strings.Split(setPart, ",")
		wCol := stripIdent(strings.Split(wherePart, "=")[0])
		wVal := vals[len(setClauses)]
		var aff int64
		for _, row := range c.db.rows[tbl] {
			if fmt.Sprint(row[wCol]) == fmt.Sprint(wVal) {
				for i, sc := range setClauses {
					col := stripIdent(strings.Split(sc, "=")[0])
					row[col] = vals[i]
				}
				aff++
			}
		}
		return rbacSQLResult{aff: aff}, nil
	}

	if strings.HasPrefix(up, "DELETE FROM") {
		rest := strings.TrimSpace(q[len("DELETE FROM"):])
		whereIdx := strings.Index(strings.ToUpper(rest), " WHERE ")
		tbl := stripIdent(rest[:whereIdx])
		wherePart := strings.TrimSpace(rest[whereIdx+7:])
		wCol := stripIdent(strings.Split(wherePart, "=")[0])
		wVal := vals[0]
		kept := make([]map[string]any, 0, len(c.db.rows[tbl]))
		var aff int64
		for _, row := range c.db.rows[tbl] {
			if fmt.Sprint(row[wCol]) == fmt.Sprint(wVal) {
				aff++
				continue
			}
			kept = append(kept, row)
		}
		c.db.rows[tbl] = kept
		return rbacSQLResult{aff: aff}, nil
	}

	return rbacSQLResult{}, nil
}

func (c *rbacSQLConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.db.mu.Lock()
	defer c.db.mu.Unlock()
	q := strings.TrimSpace(query)
	if c.db.failQuerySubstr != "" && strings.Contains(q, c.db.failQuerySubstr) {
		return nil, fmt.Errorf("injected query error on %s", c.db.failQuerySubstr)
	}
	up := strings.ToUpper(q)
	if strings.Contains(up, "SQLITE_MASTER") {
		names := make([]string, 0, len(c.db.tables))
		for name, ok := range c.db.tables {
			if ok {
				names = append(names, name)
			}
		}
		sort.Strings(names)
		data := make([][]driver.Value, len(names))
		for i, n := range names {
			data[i] = []driver.Value{n}
		}
		return &rbacSQLRows{cols: []string{"name"}, data: data}, nil
	}
	vals := make([]any, len(args))
	for i, a := range args {
		vals[i] = a.Value
	}

	fromIdx := strings.Index(up, " FROM ")
	if fromIdx < 0 {
		return &rbacSQLRows{}, nil
	}
	afterFrom := strings.TrimSpace(q[fromIdx+6:])
	endTbl := len(afterFrom)
	for _, kw := range []string{" WHERE ", " ORDER BY ", " LIMIT "} {
		if idx := strings.Index(strings.ToUpper(afterFrom), kw); idx >= 0 && idx < endTbl {
			endTbl = idx
		}
	}
	tbl := stripIdent(afterFrom[:endTbl])

	// Filter WHERE col = ? or col IN (?, ...) (supports AND)
	type cond struct {
		col   string
		isIn  bool
		count int
	}
	var conds []cond
	if wi := strings.Index(strings.ToUpper(afterFrom), " WHERE "); wi >= 0 {
		wStr := afterFrom[wi+7:]
		for _, kw := range []string{" ORDER BY ", " LIMIT "} {
			if idx := strings.Index(strings.ToUpper(wStr), kw); idx >= 0 {
				wStr = wStr[:idx]
			}
		}
		for _, part := range strings.Split(wStr, " AND ") {
			upPart := strings.ToUpper(part)
			if inIdx := strings.Index(upPart, " IN "); inIdx > 0 {
				col := stripIdent(part[:inIdx])
				cnt := strings.Count(part[inIdx:], "?")
				if cnt == 0 {
					cnt = strings.Count(part[inIdx:], "$")
				}
				conds = append(conds, cond{col: col, isIn: true, count: cnt})
			} else if eqIdx := strings.IndexByte(part, '='); eqIdx > 0 {
				col := stripIdent(part[:eqIdx])
				conds = append(conds, cond{col: col, isIn: false, count: 1})
			}
		}
	}

	matched := make([]map[string]any, 0)
	for _, row := range c.db.rows[tbl] {
		ok := true
		argIdx := 0
		for _, cd := range conds {
			if cd.isIn {
				hit := false
				for j := 0; j < cd.count && argIdx+j < len(vals); j++ {
					if fmt.Sprint(row[cd.col]) == fmt.Sprint(vals[argIdx+j]) {
						hit = true
						break
					}
				}
				argIdx += cd.count
				if !hit {
					ok = false
					break
				}
			} else {
				if argIdx >= len(vals) || fmt.Sprint(row[cd.col]) != fmt.Sprint(vals[argIdx]) {
					ok = false
					break
				}
				argIdx++
			}
		}
		if ok {
			matched = append(matched, row)
		}
	}

	if len(matched) == 0 {
		return &rbacSQLRows{cols: []string{"id"}}, nil
	}
	colSet := map[string]bool{}
	for _, r := range matched {
		for k := range r {
			colSet[k] = true
		}
	}
	cols := make([]string, 0, len(colSet))
	for k := range colSet {
		cols = append(cols, k)
	}
	sort.Strings(cols)

	data := make([][]driver.Value, 0, len(matched))
	for _, r := range matched {
		dv := make([]driver.Value, len(cols))
		for i, col := range cols {
			v := r[col]
			switch x := v.(type) {
			case int64, float64, bool, string, []byte, nil:
				dv[i] = x
			case int:
				dv[i] = int64(x)
			default:
				dv[i] = fmt.Sprint(x)
			}
		}
		data = append(data, dv)
	}
	return &rbacSQLRows{cols: cols, data: data}, nil
}

func TestPermissionManagerSQLDatabaseBackedAllSevenTables(t *testing.T) {
	rbacSQLOnce.Do(func() {
		sql.Register("lynrbac_sqlite", &rbacSQLDriver{})
	})
	dsn := fmt.Sprintf("rbac_dsn_%d", atomic.AddInt64(&rbacSQLSeq, 1))
	mock := newRbacMockDB()
	rbacSQLMu.Lock()
	rbacSQLReg[dsn] = mock
	rbacSQLMu.Unlock()
	t.Cleanup(func() {
		rbacSQLMu.Lock()
		delete(rbacSQLReg, dsn)
		rbacSQLMu.Unlock()
	})

	conn, err := db.Connect("lynrbac_sqlite", dsn, dsn)
	if err != nil {
		t.Fatalf("db.Connect: %v", err)
	}
	t.Cleanup(func() { _ = conn.DB.Close() })

	ctx := context.Background()
	pm := auth.NewPermissionManager(auth.NewManager(nil))
	pm.SetDB(conn)
	if pm.StorageMode() != "database" {
		t.Fatalf("expected StorageMode=database, got %q", pm.StorageMode())
	}

	if err := pm.EnsureTables(ctx); err != nil {
		t.Fatalf("EnsureTables: %v", err)
	}

	wantTables := []string{
		auth.TablePermissionObjects,
		auth.TableRoles,
		auth.TableRolePermissions,
		auth.TableUserGroups,
		auth.TableUserGroupMembers,
		auth.TableGroupRoles,
		auth.TableUserRoles,
	}
	for _, tbl := range wantTables {
		if !mock.tables[tbl] {
			t.Errorf("expected SQL table %q to be created, created=%v", tbl, mock.created)
		}
	}

	// Custom permission CRUD via SQL
	if _, err := pm.SaveCustomPermission(ctx, "orders.refund", "Refund Orders", "Orders", "Issue refunds"); err != nil {
		t.Fatalf("SaveCustomPermission SQL: %v", err)
	}
	if custom, err := pm.ListCustomPermissions(ctx); err != nil || len(custom) != 1 || custom[0].Key != "orders.refund" {
		t.Fatalf("ListCustomPermissions SQL: %+v (err=%v)", custom, err)
	}

	// Role + Group + Effective evaluation via SQL
	r, err := pm.CreateRole(ctx, "Support Lead", "support_lead", "Handle refunds", []string{"orders.refund", "tickets.*"})
	if err != nil {
		t.Fatalf("CreateRole SQL: %v", err)
	}
	g, err := pm.CreateUserGroup(ctx, "Support Team", "support", "Customer support", []int64{r.ID}, []string{"42"})
	if err != nil {
		t.Fatalf("CreateUserGroup SQL: %v", err)
	}

	u := &auth.User{ID: "42", Name: "Support Agent", Role: "member"}
	if !pm.Allowed("orders.refund", u) {
		t.Fatal("expected SQL-backed RBAC to allow orders.refund for user 42")
	}
	if !pm.Allowed("tickets.close", u) {
		t.Fatal("expected SQL-backed RBAC to allow wildcard tickets.* for user 42")
	}
	if pm.Allowed("billing.delete", u) {
		t.Fatal("expected SQL-backed RBAC to deny billing.delete for user 42")
	}

	ins, err := pm.InspectUser(ctx, "42")
	if err != nil {
		t.Fatalf("InspectUser SQL: %v", err)
	}
	if len(ins.Groups) != 1 || ins.Groups[0].ID != g.ID || len(ins.Roles) != 1 || ins.Roles[0].ID != r.ID {
		t.Fatalf("unexpected SQL InspectUser: %+v", ins)
	}

	if ok, err := pm.DeleteUserGroup(ctx, g.ID); err != nil || !ok {
		t.Fatalf("DeleteUserGroup SQL: ok=%v err=%v", ok, err)
	}
	if ok, err := pm.DeleteRole(ctx, r.ID); err != nil || !ok {
		t.Fatalf("DeleteRole SQL: ok=%v err=%v", ok, err)
	}
	if ok, err := pm.DeleteCustomPermission(ctx, "orders.refund"); err != nil || !ok {
		t.Fatalf("DeleteCustomPermission SQL: ok=%v err=%v", ok, err)
	}
}

func keysOf[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func connectRbacMockDB(t *testing.T) (*db.Connection, *rbacMockDB) {
	t.Helper()
	rbacSQLOnce.Do(func() {
		sql.Register("lynrbac_sqlite", &rbacSQLDriver{})
	})
	dsn := fmt.Sprintf("rbac_dsn_%d", atomic.AddInt64(&rbacSQLSeq, 1))
	mock := newRbacMockDB()
	rbacSQLMu.Lock()
	rbacSQLReg[dsn] = mock
	rbacSQLMu.Unlock()
	t.Cleanup(func() {
		rbacSQLMu.Lock()
		delete(rbacSQLReg, dsn)
		rbacSQLMu.Unlock()
	})
	conn, err := db.Connect("lynrbac_sqlite", dsn, dsn)
	if err != nil {
		t.Fatalf("db.Connect: %v", err)
	}
	t.Cleanup(func() { _ = conn.DB.Close() })
	return conn, mock
}

func TestPackageLevelPermissionWrappersAndMemoryUserProvider(t *testing.T) {
	ctx := context.Background()
	auth.ResetPermissions()
	defer auth.ResetPermissions()

	// MemoryUserProvider CRUD
	prov := auth.NewMemoryUserProvider(
		nil,
		&auth.User{ID: "u1", Name: "Alice", Email: "alice@example.com", Role: "editor"},
	)
	prov.Add(nil)
	prov.Add(&auth.User{ID: "u2", Name: "Bob", Email: "bob@example.com", Role: "viewer"})
	// Replace existing ID
	prov.Add(&auth.User{ID: "u1", Name: "Alice Updated", Email: "alice@example.com", Role: "editor"})

	if u, err := prov.FindByEmail("ALICE@example.com"); err != nil || u == nil || u.Name != "Alice Updated" {
		t.Fatalf("FindByEmail email match failed: u=%+v err=%v", u, err)
	}
	if u, err := prov.FindByEmail("Bob"); err != nil || u == nil || u.ID != "u2" {
		t.Fatalf("FindByEmail name match failed: u=%+v err=%v", u, err)
	}
	if u, err := prov.FindByEmail("nobody@example.com"); err != nil || u != nil {
		t.Fatalf("expected nil on missing email, got u=%+v err=%v", u, err)
	}
	if u, err := prov.FindByID("u2"); err != nil || u == nil || u.Email != "bob@example.com" {
		t.Fatalf("FindByID failed: u=%+v err=%v", u, err)
	}
	if u, err := prov.FindByID("missing"); err != nil || u != nil {
		t.Fatalf("expected nil on missing ID, got u=%+v err=%v", u, err)
	}
	allUsers, err := prov.ListUsers()
	if err != nil || len(allUsers) != 2 {
		t.Fatalf("ListUsers failed: len=%d err=%v", len(allUsers), err)
	}

	origProv := auth.Default.Provider
	auth.Default.Provider = prov
	defer func() { auth.Default.Provider = origProv }()

	// DefinePermission & DefinedPermissions
	if err := auth.DefinePermission("   ", "", "", ""); err == nil {
		t.Fatal("expected error for blank permission key")
	}
	if err := auth.DefinePermission("orders.approve", "", "", "Approve pending orders"); err != nil {
		t.Fatalf("DefinePermission: %v", err)
	}
	if err := auth.DefinePermission("billing.refund", "Refund Billing", "Finance", ""); err != nil {
		t.Fatalf("DefinePermission 2: %v", err)
	}
	defs := auth.DefaultPermissions.DefinedPermissions()
	if len(defs) != 2 || defs[0].Key != "billing.refund" || defs[1].Key != "orders.approve" || defs[1].Category != "Orders" {
		t.Fatalf("unexpected DefinedPermissions: %+v", defs)
	}

	// EnsurePermissionTables (no-op in memory)
	if err := auth.EnsurePermissionTables(ctx); err != nil {
		t.Fatalf("EnsurePermissionTables memory: %v", err)
	}

	// SaveCustomPermission & DeleteCustomPermission via package wrappers
	if _, err := auth.SaveCustomPermission(ctx, "custom.flag", "", "", ""); err != nil {
		t.Fatalf("SaveCustomPermission: %v", err)
	}

	// Roles CRUD via package wrappers
	r1, err := auth.CreateRole(ctx, "Editor", "", "Content editors", []string{"orders.approve"})
	if err != nil {
		t.Fatalf("CreateRole: %v", err)
	}
	if _, err := auth.GetRole(ctx, r1.ID); err != nil {
		t.Fatalf("GetRole: %v", err)
	}
	if roles, err := auth.ListRoles(ctx); err != nil || len(roles) != 1 {
		t.Fatalf("ListRoles: %+v err=%v", roles, err)
	}
	if _, err := auth.UpdateRole(ctx, r1.ID, "Lead Editor", "Leads", []string{"orders.approve", "custom.flag"}, "editor"); err != nil {
		t.Fatalf("UpdateRole: %v", err)
	}
	if _, err := auth.SetRolePermissions(ctx, r1.ID, []string{"orders.approve", "custom.flag"}); err != nil {
		t.Fatalf("SetRolePermissions: %v", err)
	}

	// Groups CRUD via package wrappers
	g1, err := auth.CreateUserGroup(ctx, "Ops", "", "Operations", []int64{r1.ID}, []string{"u2"})
	if err != nil {
		t.Fatalf("CreateUserGroup: %v", err)
	}
	if _, err := auth.GetUserGroup(ctx, g1.ID); err != nil {
		t.Fatalf("GetUserGroup: %v", err)
	}
	if groups, err := auth.ListUserGroups(ctx); err != nil || len(groups) != 1 {
		t.Fatalf("ListUserGroups: %+v err=%v", groups, err)
	}
	if _, err := auth.UpdateUserGroup(ctx, g1.ID, "Ops Team", "Updated", []int64{r1.ID}, []string{"u2"}, "ops_team"); err != nil {
		t.Fatalf("UpdateUserGroup: %v", err)
	}
	if _, err := auth.SetGroupRoles(ctx, g1.ID, []int64{r1.ID}); err != nil {
		t.Fatalf("SetGroupRoles: %v", err)
	}
	if _, err := auth.SetGroupMembers(ctx, g1.ID, []string{"u2"}); err != nil {
		t.Fatalf("SetGroupMembers: %v", err)
	}
	if _, err := auth.SetUserRoles(ctx, "u1", []int64{r1.ID}); err != nil {
		t.Fatalf("SetUserRoles: %v", err)
	}

	// InspectUser (resolves u1 via Provider AND matches user.Role slug "editor" + direct role!)
	ins, err := auth.InspectUser(ctx, "u1")
	if err != nil || ins.User["name"] != "Alice Updated" || len(ins.Roles) != 1 {
		t.Fatalf("InspectUser u1: %+v err=%v", ins, err)
	}

	// PermissionsAllowed, PermissionsAllowedAll, EffectivePermissions
	u1 := &auth.User{
		ID:        "u1",
		Role:      "editor",
		Abilities: []string{"extra.ability"},
		Extra:     map[string]any{"permissions": []any{"extra.from_any", 123}},
	}
	uExtraStr := &auth.User{
		ID:    "u-str",
		Extra: map[string]any{"permissions": []string{"extra.from_str"}},
	}
	if !auth.PermissionsAllowed("extra.from_str", uExtraStr) {
		t.Fatal("expected Extra []string permission granted")
	}
	if !auth.PermissionsAllowed("extra.from_any", u1) || !auth.PermissionsAllowed("extra.ability", u1) {
		t.Fatal("expected Abilities and Extra []any permissions granted")
	}
	if !auth.PermissionsAllowedAll([]string{"orders.approve", "extra.ability"}, u1) {
		t.Fatal("expected PermissionsAllowedAll true")
	}
	if len(auth.EffectivePermissions(u1)) < 3 {
		t.Fatalf("unexpected EffectivePermissions: %v", auth.EffectivePermissions(u1))
	}

	// GrantPermissions / IsAllowed / ClearPermissionGrants / SetPermissionResolver
	auth.GrantPermissions([]string{"temp.perm"})
	if !auth.IsAllowed("temp.perm") {
		t.Fatal("expected IsAllowed true with GrantPermissions")
	}
	if got := auth.DefaultPermissions.EffectivePermissions(context.Background()); len(got) != 1 || got[0] != "temp.perm" {
		t.Fatalf("unexpected EffectivePermissions(ctx) with grant: %v", got)
	}
	auth.ClearPermissionGrants()
	auth.SetPermissionResolver(func(u *auth.User) []string {
		return []string{"resolved.key"}
	})
	if !auth.IsAllowed("resolved.key") {
		t.Fatal("expected IsAllowed true with resolver")
	}
	auth.SetPermissionResolver(nil)

	// DiscoverPermissionsInDir
	discovered := auth.DiscoverPermissionsInDir(ctx, "")
	if len(discovered) == 0 {
		t.Fatal("expected DiscoverPermissionsInDir to include defined and custom perms")
	}

	// Delete custom permission detaches from memRolePerms too
	if ok, err := auth.DeleteCustomPermission(ctx, "custom.flag"); err != nil || !ok {
		t.Fatalf("DeleteCustomPermission: ok=%v err=%v", ok, err)
	}
	if ok, err := auth.DeleteUserGroup(ctx, g1.ID); err != nil || !ok {
		t.Fatalf("DeleteUserGroup: ok=%v err=%v", ok, err)
	}
	if ok, err := auth.DeleteRole(ctx, r1.ID); err != nil || !ok {
		t.Fatalf("DeleteRole: ok=%v err=%v", ok, err)
	}
}

func TestPermissionManagerEvaluatorAndEdgeCases(t *testing.T) {
	ctx := context.Background()
	mgr := auth.NewManager(nil)
	pm := auth.NewPermissionManager(mgr)

	if pm.StorageMode() != "memory" {
		t.Fatalf("expected memory storage mode, got %q", pm.StorageMode())
	}
	if pm.HasTables(ctx) {
		t.Fatal("expected HasTables false without DB")
	}
	if pm.IsActive() {
		t.Fatal("expected clean PermissionManager IsActive=false")
	}

	// ImpersonatedUser path when ctx has no HTTP request
	r1, _ := pm.CreateRole(ctx, "ImpRole", "improle", "", []string{"imp.ok"})
	if !pm.IsActive() {
		t.Fatal("expected IsActive true once memRoles non-empty")
	}
	mgr.Impersonate(&auth.User{ID: "imp1", Role: "improle"})
	if !pm.IsAllowed(context.Background(), "imp.ok") {
		t.Fatal("expected IsAllowed via ImpersonatedUser")
	}
	if eff := pm.EffectivePermissions(context.Background()); len(eff) != 1 || eff[0] != "imp.ok" {
		t.Fatalf("expected EffectivePermissions via ImpersonatedUser, got %v", eff)
	}
	mgr.Impersonate(nil)

	// HTTP request path in IsAllowed & EffectivePermissions
	wLogin := httptest.NewRecorder()
	rLogin := httptest.NewRequest(http.MethodPost, "/login", nil)
	mgr.Login(wLogin, rLogin, &auth.User{ID: "req1", Role: "improle"})
	req := httptest.NewRequest(http.MethodGet, "/test", nil)
	for _, c := range wLogin.Result().Cookies() {
		req.AddCookie(c)
	}
	reqCtx := lyn.WithHTTP(context.Background(), httptest.NewRecorder(), req)
	if !pm.IsAllowed(reqCtx, "imp.ok") {
		t.Fatal("expected IsAllowed via HTTP request in ctx")
	}
	if eff := pm.EffectivePermissions(reqCtx); len(eff) != 1 || eff[0] != "imp.ok" {
		t.Fatalf("expected EffectivePermissions via HTTP request in ctx, got %v", eff)
	}

	// Allowed / AllowedAll edge cases
	if pm.Allowed("  ", nil) {
		t.Fatal("blank expr should be false")
	}
	if pm.AllowedAll(nil, nil) {
		t.Fatal("empty exprs should be false")
	}
	if got := pm.EffectivePermissionsForUser(nil); got != nil {
		t.Fatalf("expected nil effective perms for nil user, got %v", got)
	}

	// EnforcePermissions with only non-enforced permissions -> nil
	if err := pm.EnforcePermissions(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil), "X", []lyn.PermissionMeta{
		{Key: "ui.only", Enforce: false},
	}); err != nil {
		t.Fatalf("expected nil for non-enforced perms, got %v", err)
	}

	// Memory validation & error branches
	if _, err := pm.SaveCustomPermission(ctx, "BAD KEY!", "", "", ""); err == nil {
		t.Fatal("expected invalid permission key error")
	}
	if ok, err := pm.DeleteCustomPermission(ctx, "   "); err != nil || ok {
		t.Fatalf("expected (false, nil) for blank key delete, got (%v, %v)", ok, err)
	}
	if r, err := pm.GetRole(ctx, 9999); err != nil || r != nil {
		t.Fatalf("expected nil role for unknown id, got (%+v, %v)", r, err)
	}
	if _, err := pm.CreateRole(ctx, "   ", "", "", nil); err == nil {
		t.Fatal("expected empty role name error")
	}
	if _, err := pm.CreateRole(ctx, "Dup", "improle", "", nil); err == nil {
		t.Fatal("expected duplicate role slug error in memory")
	}
	r2, _ := pm.CreateRole(ctx, "Second", "second", "", nil)
	if _, err := pm.UpdateRole(ctx, r1.ID, "   ", "", nil, ""); err == nil {
		t.Fatal("expected empty role name error on update")
	}
	if _, err := pm.UpdateRole(ctx, 9999, "Ghost", "", nil, ""); err == nil {
		t.Fatal("expected not found error on update")
	}
	if _, err := pm.UpdateRole(ctx, r1.ID, "Clash", "", nil, "second"); err == nil {
		t.Fatal("expected slug clash error on update in memory")
	}

	if g, err := pm.GetUserGroup(ctx, 9999); err != nil || g != nil {
		t.Fatalf("expected nil group for unknown id, got (%+v, %v)", g, err)
	}
	if _, err := pm.CreateUserGroup(ctx, "   ", "", "", nil, nil); err == nil {
		t.Fatal("expected empty group name error")
	}
	g1, _ := pm.CreateUserGroup(ctx, "Alpha", "alpha", "", []int64{r1.ID}, []string{"u1"})
	g2, _ := pm.CreateUserGroup(ctx, "Beta", "beta", "", nil, nil)
	if _, err := pm.CreateUserGroup(ctx, "Dup", "alpha", "", nil, nil); err == nil {
		t.Fatal("expected duplicate group slug error in memory")
	}
	if _, err := pm.UpdateUserGroup(ctx, g1.ID, "   ", "", nil, nil, ""); err == nil {
		t.Fatal("expected empty group name error on update")
	}
	if _, err := pm.UpdateUserGroup(ctx, 9999, "Ghost", "", nil, nil, ""); err == nil {
		t.Fatal("expected not found group error on update")
	}
	if _, err := pm.UpdateUserGroup(ctx, g1.ID, "Clash", "", nil, nil, "beta"); err == nil {
		t.Fatal("expected group slug clash error on update in memory")
	}
	if _, err := pm.UpdateUserGroup(ctx, g1.ID, "Alpha Renamed", "Desc", nil, nil, "alpha_new"); err != nil {
		t.Fatalf("unexpected error updating group slug: %v", err)
	}
	if _, err := pm.SetUserRoles(ctx, "   ", []int64{r1.ID}); err == nil {
		t.Fatal("expected empty user id error")
	}
	_, _ = pm.SetUserRoles(ctx, "u1", []int64{r1.ID, r2.ID})
	// Deleting role cleans up memGroupRoles and memUserRoles
	if ok, err := pm.DeleteRole(ctx, r1.ID); err != nil || !ok {
		t.Fatalf("DeleteRole: ok=%v err=%v", ok, err)
	}
	_ = g2
	// Reset clears everything
	pm.Reset()
	if pm.IsActive() {
		t.Fatal("expected IsActive false after Reset")
	}
}

func TestPermissionManagerSQLComprehensiveAndErrors(t *testing.T) {
	ctx := context.Background()
	conn, mock := connectRbacMockDB(t)
	pm := auth.NewPermissionManager(auth.NewManager(nil))
	pm.SetDB(conn)

	// Before EnsureTables: HasTables=false, IsActive=false, List* return empty gracefully.
	if pm.HasTables(ctx) {
		t.Fatal("expected HasTables false before tables created")
	}
	if pm.IsActive() {
		t.Fatal("expected IsActive false before tables created")
	}
	if cp, err := pm.ListCustomPermissions(ctx); err != nil || cp != nil {
		t.Fatalf("expected (nil, nil) custom perms before tables, got (%+v, %v)", cp, err)
	}
	if roles, err := pm.ListRoles(ctx); err != nil || len(roles) != 0 {
		t.Fatalf("expected empty roles before tables, got (%+v, %v)", roles, err)
	}
	if groups, err := pm.ListUserGroups(ctx); err != nil || len(groups) != 0 {
		t.Fatalf("expected empty groups before tables, got (%+v, %v)", groups, err)
	}

	// HasTables error branch when sqlite_master query fails.
	mock.failQuerySubstr = "sqlite_master"
	if pm.HasTables(ctx) {
		t.Fatal("expected HasTables false on query error")
	}
	mock.failQuerySubstr = ""

	// EnsureTables error on each of the 7 CREATE TABLE statements.
	allTables := []string{
		auth.TablePermissionObjects,
		auth.TableRoles,
		auth.TableRolePermissions,
		auth.TableUserGroups,
		auth.TableUserGroupMembers,
		auth.TableGroupRoles,
		auth.TableUserRoles,
	}
	for _, tbl := range allTables {
		mock.failExecSubstr = tbl
		if err := pm.EnsureTables(ctx); err == nil {
			t.Fatalf("expected EnsureTables to fail when CREATE TABLE %s fails", tbl)
		}
	}
	mock.failExecSubstr = ""

	// Now create all tables and verify HasTables via sqlite_master BEFORE tablesEnsured flag is cached on a second manager.
	if err := pm.EnsureTables(ctx); err != nil {
		t.Fatalf("EnsureTables: %v", err)
	}
	// Second EnsureTables hits cached tablesEnsured fast path.
	if err := pm.EnsureTables(ctx); err != nil {
		t.Fatalf("EnsureTables cached: %v", err)
	}
	pm2 := auth.NewPermissionManager(auth.NewManager(nil))
	pm2.SetDB(conn)
	if !pm2.HasTables(ctx) || !pm2.IsActive() {
		t.Fatal("expected second PermissionManager to detect existing SQL tables via HasTables")
	}

	// SaveCustomPermission insert + update existing + blank row skipped in ListCustomPermissions.
	if _, err := pm.SaveCustomPermission(ctx, "inv.read", "Read Inv", "Inv", "Desc 1"); err != nil {
		t.Fatalf("SaveCustomPermission insert: %v", err)
	}
	if _, err := pm.SaveCustomPermission(ctx, "inv.read", "Read Inventory", "Inventory", "Desc 2"); err != nil {
		t.Fatalf("SaveCustomPermission update: %v", err)
	}
	mock.rows[auth.TablePermissionObjects] = append(mock.rows[auth.TablePermissionObjects], map[string]any{
		"id": int64(999), "perm_key": "   ", "label": "Blank",
	})
	if list, err := pm.ListCustomPermissions(ctx); err != nil || len(list) != 1 || list[0].Label != "Read Inventory" {
		t.Fatalf("unexpected ListCustomPermissions after update: %+v err=%v", list, err)
	}

	// CreateRole with isSystem=true and zeroLastID fallback lookup.
	mock.zeroLastID = true
	r1, err := pm.CreateRole(ctx, "Admin Role", "admin_role", "System admin", []string{"inv.*"}, true)
	mock.zeroLastID = false
	if err != nil || !r1.IsSystem || r1.ID <= 0 {
		t.Fatalf("CreateRole system + zeroLastID: %+v err=%v", r1, err)
	}
	// Duplicate role slug via SQL.
	if _, err := pm.CreateRole(ctx, "Dup", "admin_role", "", nil); err == nil {
		t.Fatal("expected duplicate SQL role slug error")
	}
	r2, err := pm.CreateRole(ctx, "Viewer", "viewer", "", []string{"inv.read"})
	if err != nil {
		t.Fatalf("CreateRole r2: %v", err)
	}

	// UpdateRole via SQL: not found, slug clash, valid update with slug + permissions.
	if _, err := pm.UpdateRole(ctx, 99999, "Missing", "", nil, ""); err == nil {
		t.Fatal("expected not found SQL UpdateRole error")
	}
	if _, err := pm.UpdateRole(ctx, r1.ID, "Clash", "", nil, "viewer"); err == nil {
		t.Fatal("expected SQL role slug clash error")
	}
	updatedR, err := pm.UpdateRole(ctx, r1.ID, "Super Admin", "Updated desc", []string{"inv.*", "orders.read"}, "super_admin")
	if err != nil || updatedR.Slug != "super_admin" || len(updatedR.Permissions) != 2 {
		t.Fatalf("SQL UpdateRole failed: %+v err=%v", updatedR, err)
	}

	// CreateUserGroup with zeroLastID fallback, duplicate slug, UpdateUserGroup (not found, clash, valid).
	mock.zeroLastID = true
	g1, err := pm.CreateUserGroup(ctx, "Team A", "team_a", "A", []int64{r1.ID}, []string{"u-sql"})
	mock.zeroLastID = false
	if err != nil || g1.ID <= 0 {
		t.Fatalf("CreateUserGroup SQL zeroLastID: %+v err=%v", g1, err)
	}
	if _, err := pm.CreateUserGroup(ctx, "Dup", "team_a", "", nil, nil); err == nil {
		t.Fatal("expected duplicate SQL group slug error")
	}
	g2, _ := pm.CreateUserGroup(ctx, "Team B", "team_b", "B", nil, nil)
	if _, err := pm.UpdateUserGroup(ctx, 99999, "Ghost", "", nil, nil, ""); err == nil {
		t.Fatal("expected SQL group not found error")
	}
	if _, err := pm.UpdateUserGroup(ctx, g1.ID, "Clash", "", nil, nil, "team_b"); err == nil {
		t.Fatal("expected SQL group slug clash error")
	}
	updatedG, err := pm.UpdateUserGroup(ctx, g1.ID, "Team Alpha", "Updated", []int64{r1.ID, r2.ID}, []string{"u-sql", "u-2"}, "team_alpha")
	if err != nil || updatedG.Slug != "team_alpha" || updatedG.MemberCount != 2 || len(updatedG.RoleIDs) != 2 {
		t.Fatalf("SQL UpdateUserGroup failed: %+v err=%v", updatedG, err)
	}
	_ = g2

	// SetUserRoles via SQL + DB users table lookup in InspectUser + user.Role slug match in userRoleIDsDB!
	if _, err := pm.SetUserRoles(ctx, "u-sql", []int64{r2.ID}); err != nil {
		t.Fatalf("SQL SetUserRoles: %v", err)
	}
	mock.rows["users"] = []map[string]any{
		{"id": "u-sql", "name": "SQL User", "email": "sql@example.com", "role": "viewer"},
	}
	ins, err := pm.InspectUser(ctx, "u-sql")
	if err != nil || ins.User["email"] != "sql@example.com" || len(ins.Roles) != 2 {
		t.Fatalf("SQL InspectUser failed: %+v err=%v", ins, err)
	}
	if !pm.Allowed("inv.read", &auth.User{ID: "", Role: "viewer"}) {
		t.Fatal("expected SQL user.Role slug match to grant inv.read")
	}

	// Inject SQL error paths across CRUD methods.
	mock.failQuerySubstr = auth.TablePermissionObjects
	if _, err := pm.ListCustomPermissions(ctx); err == nil {
		t.Fatal("expected ListCustomPermissions query error")
	}
	if _, err := pm.SaveCustomPermission(ctx, "x.y", "", "", ""); err == nil {
		t.Fatal("expected SaveCustomPermission select error")
	}
	mock.failQuerySubstr = ""

	mock.failExecSubstr = auth.TablePermissionObjects
	if _, err := pm.SaveCustomPermission(ctx, "x.y", "", "", ""); err == nil {
		t.Fatal("expected SaveCustomPermission insert error")
	}
	if _, err := pm.DeleteCustomPermission(ctx, "inv.read"); err == nil {
		t.Fatal("expected DeleteCustomPermission delete error")
	}
	mock.failExecSubstr = ""

	mock.failQuerySubstr = auth.TableRoles
	if _, err := pm.ListRoles(ctx); err == nil {
		t.Fatal("expected ListRoles query error")
	}
	if _, err := pm.GetRole(ctx, r1.ID); err == nil {
		t.Fatal("expected GetRole error")
	}
	if _, err := pm.UpdateRole(ctx, r1.ID, "X", "", nil, ""); err == nil {
		t.Fatal("expected UpdateRole select error")
	}
	if _, err := pm.ListUserGroups(ctx); err == nil {
		t.Fatal("expected ListUserGroups error when ListRoles fails")
	}
	if _, err := pm.GetUserGroup(ctx, g1.ID); err == nil {
		t.Fatal("expected GetUserGroup error")
	}
	if _, err := pm.InspectUser(ctx, "u-sql"); err == nil {
		t.Fatal("expected InspectUser error when ListRoles fails")
	}
	mock.failQuerySubstr = ""

	mock.failExecSubstr = auth.TableRoles
	if _, err := pm.CreateRole(ctx, "FailRole", "fail_role", "", nil); err == nil {
		t.Fatal("expected CreateRole insert error")
	}
	if _, err := pm.UpdateRole(ctx, r1.ID, "FailUpd", "", nil, ""); err == nil {
		t.Fatal("expected UpdateRole update error")
	}
	if _, err := pm.DeleteRole(ctx, r1.ID); err == nil {
		t.Fatal("expected DeleteRole delete error")
	}
	mock.failExecSubstr = ""

	mock.failExecSubstr = auth.TableRolePermissions
	if _, err := pm.SetRolePermissions(ctx, r1.ID, []string{"a.b"}); err == nil {
		t.Fatal("expected SetRolePermissions delete error")
	}
	if _, err := pm.UpdateRole(ctx, r1.ID, "FailPerms", "", []string{"a.b"}, ""); err == nil {
		t.Fatal("expected UpdateRole SetRolePermissions error")
	}
	mock.failExecSubstr = ""

	mock.failQuerySubstr = auth.TableUserGroups
	if _, err := pm.ListUserGroups(ctx); err == nil {
		t.Fatal("expected ListUserGroups query error")
	}
	if _, err := pm.UpdateUserGroup(ctx, g1.ID, "X", "", nil, nil, ""); err == nil {
		t.Fatal("expected UpdateUserGroup select error")
	}
	if _, err := pm.InspectUser(ctx, "u-sql"); err == nil {
		t.Fatal("expected InspectUser error when ListUserGroups fails")
	}
	mock.failQuerySubstr = ""

	mock.failExecSubstr = auth.TableUserGroups
	if _, err := pm.CreateUserGroup(ctx, "FailGrp", "fail_grp", "", nil, nil); err == nil {
		t.Fatal("expected CreateUserGroup insert error")
	}
	if _, err := pm.UpdateUserGroup(ctx, g1.ID, "FailUpd", "", nil, nil, ""); err == nil {
		t.Fatal("expected UpdateUserGroup update error")
	}
	if _, err := pm.DeleteUserGroup(ctx, g1.ID); err == nil {
		t.Fatal("expected DeleteUserGroup delete error")
	}
	mock.failExecSubstr = ""

	mock.failExecSubstr = auth.TableGroupRoles
	if _, err := pm.SetGroupRoles(ctx, g1.ID, []int64{r1.ID}); err == nil {
		t.Fatal("expected SetGroupRoles error")
	}
	if _, err := pm.UpdateUserGroup(ctx, g1.ID, "FailGR", "", []int64{r1.ID}, nil, ""); err == nil {
		t.Fatal("expected UpdateUserGroup SetGroupRoles error")
	}
	mock.failExecSubstr = ""

	mock.failExecSubstr = auth.TableUserGroupMembers
	if _, err := pm.SetGroupMembers(ctx, g1.ID, []string{"u1"}); err == nil {
		t.Fatal("expected SetGroupMembers error")
	}
	if _, err := pm.UpdateUserGroup(ctx, g1.ID, "FailGM", "", nil, []string{"u1"}, ""); err == nil {
		t.Fatal("expected UpdateUserGroup SetGroupMembers error")
	}
	mock.failExecSubstr = ""

	mock.failExecSubstr = auth.TableUserRoles
	if _, err := pm.SetUserRoles(ctx, "u-sql", []int64{r1.ID}); err == nil {
		t.Fatal("expected SetUserRoles error")
	}
	mock.failExecSubstr = ""
}

func TestPermissionDiscoveryRichPatterns(t *testing.T) {
	dir := t.TempDir()
	// Skipped dirs and non-code files
	for _, d := range []string{".git", "node_modules", "vendor", "dist", "testdata", "pages"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(dir, "node_modules", "skip.lyng"), []byte(`<div permission="should.skip" />`), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "pages", "notes.txt"), []byte(`isAllowed("txt.skip")`), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "pages", "empty.lyng"), []byte(""), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "pages", "ignored_test.go"), []byte(`auth.IsAllowed("test.skip")`), 0o644)

	lyngRich := `package pages

//lyn:permission
//lyn:permission reports.run label="Run Reports" category="Analytics" description="Run SQL reports"
func runReport() {
	_ = lyn.IsAllowed("reports.run")
	_ = auth.IsAllowed('reports.share')
	_ = auth.PermissionsAllowed("reports.audit", nil)
	return (
		<div>
			<span permission='reports.view_inline'>Hi</span>
			{isAllowed("reports.jsx_flow") ? <b>Yes</b> : nil}
		</div>
	)
}

func DuplicatePanel() {
	return (
		<div>
			<div permission="reports.run" />
			<div permission="reports.run" />
		</div>
	)
}
`
	if err := os.WriteFile(filepath.Join(dir, "pages", "reports.lyng"), []byte(lyngRich), 0o644); err != nil {
		t.Fatal(err)
	}

	lyn.ResetRegisteredPermissions()
	defer lyn.ResetRegisteredPermissions()
	lyn.RegisterPermission(lyn.PermissionMeta{
		Key:         "reports.compiled",
		Label:       "Compiled Report",
		Group:       "Analytics",
		Description: "From init()",
		Component:   "CompiledComp",
		SourceFile:  "pages/compiled.lyng",
	})
	// Also enrich an existing key discovered from file with custom permission + DefinePermission
	pm := auth.NewPermissionManager(auth.NewManager(nil))
	_ = pm.DefinePermission("reports.share", "Share Reports", "Analytics", "Share with team")
	_, _ = pm.SaveCustomPermission(context.Background(), "reports.share", "Share Reports Custom", "Analytics", "Custom desc")

	found := pm.DiscoverInDir(context.Background(), dir)
	byKey := map[string]auth.PermissionObject{}
	for _, p := range found {
		byKey[p.Key] = p
	}
	for _, must := range []string{"reports.run", "reports.share", "reports.audit", "reports.view_inline", "reports.jsx_flow", "reports.compiled"} {
		if _, ok := byKey[must]; !ok {
			t.Errorf("missing expected key %q in %v", must, keysOf(byKey))
		}
	}
	for _, mustNot := range []string{"should.skip", "txt.skip", "test.skip"} {
		if _, ok := byKey[mustNot]; ok {
			t.Errorf("unexpected skipped key %q discovered", mustNot)
		}
	}
	if !byKey["reports.share"].IsCustom {
		t.Error("expected reports.share to be marked IsCustom after custom merge")
	}
	hasJSXFlow := false
	for _, s := range byKey["reports.jsx_flow"].Sources {
		if s.Kind == "jsx_flow" {
			hasJSXFlow = true
		}
	}
	if !hasJSXFlow {
		t.Errorf("expected jsx_flow source for reports.jsx_flow, got %+v", byKey["reports.jsx_flow"].Sources)
	}
}

// In production the source files are read once, in development each time.
func TestDiscoverReadsSourcesOnceInProduction(t *testing.T) {
	dir := t.TempDir()
	write := func(key string) {
		if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\nvar _ = auth.IsAllowed(\""+key+"\")\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for env, want := range map[string]string{"production": "invoices.read", "test": "invoices.write"} {
		t.Setenv("APP_ENV", env)
		pm := auth.NewPermissionManager(nil)
		write("invoices.read")
		pm.DiscoverInDir(context.Background(), dir)
		write("invoices.write")
		found := ""
		for _, p := range pm.DiscoverInDir(context.Background(), dir) {
			if strings.HasPrefix(p.Key, "invoices.") {
				found += p.Key
			}
		}
		if found != want {
			t.Errorf("%s: %q, want %q", env, found, want)
		}
	}
}
