// Package app starts the Tea Shop: .env, lyn.json, demo accounts with roles, and the Admin Console's tabs.
// main.go calls Boot (lyn.json's "bootstrap").
package app

import (
	"context"
	"runtime"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/config"
	"github.com/lynjsx/lyn-go/src/db"
)

// Boot loads .env and lyn.json and sets up auth and the Admin Console.
func Boot() *lyn.App {
	_ = config.LoadEnv(".env")
	seedDemoAuthAndRBAC()
	configureAdminGroups()

	app := lyn.FromConfig("lyn.json")
	db.UseProject(app)
	app.Enforcer = auth.Default
	return app
}

func seedDemoAuthAndRBAC() {
	pwHash, _ := auth.HashPassword("teashop123")
	auth.Default.Provider = auth.NewMemoryUserProvider(
		&auth.User{ID: "1", Name: "Ada Admin", Email: "admin@teashop.local", Role: "admin", PasswordHash: pwHash},
		&auth.User{ID: "2", Name: "Maya Merch", Email: "manager@teashop.local", Role: "manager", PasswordHash: pwHash},
		&auth.User{ID: "3", Name: "Leo Analyst", Email: "viewer@teashop.local", Role: "member", PasswordHash: pwHash},
	)

	ctx := context.Background()
	_ = auth.DefinePermission("admin.access", "Access Admin Console", "Admin", "Sign in to /_lyn/admin")
	_ = auth.DefinePermission("catalog.view", "View Catalog", "Catalog", "Inspect products in Admin")
	_ = auth.DefinePermission("catalog.manage", "Manage Catalog", "Catalog", "Create or edit products")
	_ = auth.DefinePermission("catalog.export", "Export Catalog", "Catalog", "Export catalog data")
	_ = auth.DefinePermission("catalog.import", "Import Catalog CSV", "Catalog", "Bulk import products from CSV")
	_ = auth.DefinePermission("ops.reset_carts", "Reset Shopping Carts", "Operations", "Clear active server carts")

	superRole, _ := auth.CreateRole(ctx, "Super Admin", "admin", "Full wildcard access across the Tea Shop", []string{"*"}, true)
	merchRole, _ := auth.CreateRole(ctx, "Catalog Manager", "catalog_manager", "Manage catalog items and bulk CSV imports", []string{"admin.access", "catalog.*"})
	analystRole, _ := auth.CreateRole(ctx, "Store Analyst", "store_analyst", "Read-only catalog inspection and export", []string{"catalog.view", "catalog.export"})

	if superRole != nil {
		_, _ = auth.CreateUserGroup(ctx, "Store Admins", "store_admins", "Full store operators", []int64{superRole.ID}, []string{"1"})
	}
	if merchRole != nil {
		_, _ = auth.CreateUserGroup(ctx, "Merchandising", "merchandising", "Catalog & CSV import team", []int64{merchRole.ID}, []string{"2"})
	}
	if analystRole != nil {
		_, _ = auth.CreateUserGroup(ctx, "Analysts", "analysts", "Read-only analytics users", []int64{analystRole.ID}, []string{"3"})
	}
}

func configureAdminGroups() {
	lyn.AdminGroup("Dashboard", "dashboard", 10, "Live store KPIs and catalog pricing charts")
	lyn.AdminGroup("Catalog", "database", 20, "Products table, creation form, and bulk CSV import")
	lyn.AdminGroup("Operations", "settings", 30, "Maintenance actions and Go runtime diagnostics")

	lyn.AdminRegister("ops.runtime_info", func() map[string]any {
		return map[string]any{
			"goVersion":  runtime.Version(),
			"goroutines": runtime.NumGoroutine(),
			"cpus":       runtime.NumCPU(),
		}
	}, lyn.AdminMeta{
		Group:       "Operations",
		Type:        lyn.AdminDetail,
		Title:       "Go Runtime Snapshot",
		Description: "Live Go runtime telemetry for the Tea Shop server",
		Order:       20,
	})
}
