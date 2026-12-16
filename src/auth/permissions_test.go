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
	mu       sync.Mutex
	tables   map[string]bool
	nextID   map[string]int64
	rows     map[string][]map[string]any
	created  []string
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
	up := strings.ToUpper(q)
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
	up := strings.ToUpper(q)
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

	conn, err := db.Connect("lynrbac_sqlite", dsn)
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
