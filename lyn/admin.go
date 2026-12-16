package lyn

import (
	"fmt"
	"strings"
	"sync"
)

// Built-in `/_lyn/admin` panel renderer types.
const (
	AdminTable  = "table"
	AdminStats  = "stats"
	AdminForm   = "form"
	AdminAction = "action"
	AdminLog    = "log"
	AdminDetail = "detail"
	AdminChart  = "chart"
	AdminImport = "import"
	AdminCustom = "custom"
)

// AdminTypes lists all valid `/_lyn/admin` panel renderer types.
var AdminTypes = []string{
	AdminTable,
	AdminStats,
	AdminForm,
	AdminAction,
	AdminLog,
	AdminDetail,
	AdminChart,
	AdminImport,
	AdminCustom,
}

// ValidAdminType reports whether typ is a supported admin panel renderer type.
func ValidAdminType(typ string) bool {
	norm := strings.ToLower(strings.TrimSpace(typ))
	for _, t := range AdminTypes {
		if t == norm {
			return true
		}
	}
	return false
}

// AdminDefaultAutoLoad reports whether a renderer type auto-loads by default when it has no required inputs.
func AdminDefaultAutoLoad(typ string) bool {
	switch strings.ToLower(strings.TrimSpace(typ)) {
	case AdminTable, AdminStats, AdminLog, AdminDetail, AdminChart:
		return true
	default:
		return false
	}
}

// AdminOption represents one `<select>` option for an AdminField.
type AdminOption struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// AdminField overrides the UI input control for a single admin endpoint/RPC parameter.
type AdminField struct {
	Type        string        `json:"type,omitempty"`
	Label       string        `json:"label,omitempty"`
	Options     []AdminOption `json:"options,omitempty"`
	Placeholder string        `json:"placeholder,omitempty"`
	Help        string        `json:"help,omitempty"`
	Default     any           `json:"default,omitempty"`
	HasDefault  bool          `json:"-"`
	Required    *bool         `json:"required,omitempty"`
	Min         any           `json:"min,omitempty"`
	Max         any           `json:"max,omitempty"`
	Step        any           `json:"step,omitempty"`
	Rows        int           `json:"rows,omitempty"`
}

// AdminMeta configures how an endpoint, RPC, admin-only `.lyng` function, or programmatically
// registered Go handler appears inside `/_lyn/admin`.
type AdminMeta struct {
	Group       string                `json:"group,omitempty"`
	Type        string                `json:"type,omitempty"`
	Title       string                `json:"title,omitempty"`
	Description string                `json:"description,omitempty"`
	Icon        string                `json:"icon,omitempty"`
	Order       int                   `json:"order,omitempty"`
	GroupOrder  *int                  `json:"groupOrder,omitempty"`
	Ability     string                `json:"ability,omitempty"`
	Fields      map[string]AdminField `json:"fields,omitempty"`
	Columns     []string              `json:"columns,omitempty"`
	Confirm     string                `json:"confirm,omitempty"`
	Danger      bool                  `json:"danger,omitempty"`
	AutoLoad    *bool                 `json:"autoLoad,omitempty"`
	SubmitLabel string                `json:"submitLabel,omitempty"`
	Hidden      bool                  `json:"hidden,omitempty"`
}

// Normalize validates and applies default Group, Type, and Order to m.
func (m AdminMeta) Normalize() (AdminMeta, error) {
	out := m
	out.Group = strings.TrimSpace(out.Group)
	if out.Group == "" {
		out.Group = "General"
	}
	if strings.TrimSpace(out.Type) == "" {
		out.Type = AdminAction
	} else {
		norm := strings.ToLower(strings.TrimSpace(out.Type))
		if !ValidAdminType(norm) {
			return out, fmt.Errorf("invalid admin type %q: expected one of %s", out.Type, strings.Join(AdminTypes, ", "))
		}
		out.Type = norm
	}
	if out.Order == 0 {
		out.Order = 100
	}
	return out, nil
}

// AdminGroupConfig configures display metadata (SVG icon, tab order, description) for a group tab.
type AdminGroupConfig struct {
	Name        string `json:"name"`
	Icon        string `json:"icon,omitempty"`
	Order       int    `json:"order"`
	Description string `json:"description,omitempty"`
}

// AdminRegisteredItem stores a programmatically registered Go handler for `/_lyn/admin`.
type AdminRegisteredItem struct {
	ID         string
	Handler    any
	Meta       AdminMeta
	ParamNames []string // optional explicit parameter names for positional Go funcs
	Source     string
}

var (
	adminMu         sync.RWMutex
	adminGroups     = map[string]AdminGroupConfig{}
	adminRegistered = map[string]AdminRegisteredItem{}
	adminRegOrder   []string
	adminFuncs      = map[string]ServerFuncMeta{}
	adminFuncOrder  []string
)

// AdminGroup configures display metadata (SVG icon key, tab sort order, description)
// for a top-level group tab in `/_lyn/admin`.
func AdminGroup(name, icon string, order int, description string) {
	RegisterAdminGroup(AdminGroupConfig{
		Name:        name,
		Icon:        icon,
		Order:       order,
		Description: description,
	})
}

// RegisterAdminGroup registers or updates group tab metadata in `/_lyn/admin`.
func RegisterAdminGroup(cfg AdminGroupConfig) {
	clean := strings.TrimSpace(cfg.Name)
	if clean == "" {
		panic("lyn: AdminGroup name cannot be empty")
	}
	cfg.Name = clean
	if cfg.Order == 0 {
		cfg.Order = 100
	}
	adminMu.Lock()
	adminGroups[strings.ToLower(clean)] = cfg
	adminMu.Unlock()
}

// AdminGroups returns a copy of all programmatically configured admin groups keyed by lowercase name.
func AdminGroups() map[string]AdminGroupConfig {
	adminMu.RLock()
	defer adminMu.RUnlock()
	out := make(map[string]AdminGroupConfig, len(adminGroups))
	for k, v := range adminGroups {
		out[k] = v
	}
	return out
}

// AdminRegister registers any Go function or closure as an admin-only item in `/_lyn/admin`.
// Supported handler signatures include:
//   - `func(ctx context.Context, args map[string]any) (any, error)`
//   - `func(args map[string]any) (any, error)`
//   - Any Go function with optional leading `context.Context` / `*http.Request` and typed parameters
//     (pass optional paramNames via AdminRegisterNamed or Fields keys when Go reflection lacks names).
func AdminRegister(id string, handler any, meta AdminMeta, paramNames ...string) {
	cleanID := strings.TrimSpace(id)
	if cleanID == "" {
		panic("lyn: AdminRegister id cannot be empty")
	}
	if handler == nil {
		panic("lyn: AdminRegister handler cannot be nil")
	}
	norm, err := meta.Normalize()
	if err != nil {
		panic("lyn: " + err.Error())
	}
	adminMu.Lock()
	defer adminMu.Unlock()
	if _, exists := adminRegistered[cleanID]; !exists {
		adminRegOrder = append(adminRegOrder, cleanID)
	}
	adminRegistered[cleanID] = AdminRegisteredItem{
		ID:         cleanID,
		Handler:    handler,
		Meta:       norm,
		ParamNames: append([]string(nil), paramNames...),
	}
}

// AdminRegistered returns all programmatically registered admin items in registration order.
func AdminRegistered() []AdminRegisteredItem {
	adminMu.RLock()
	defer adminMu.RUnlock()
	out := make([]AdminRegisteredItem, 0, len(adminRegOrder))
	for _, id := range adminRegOrder {
		if it, ok := adminRegistered[id]; ok {
			out = append(out, it)
		}
	}
	return out
}

// RegisterAdminFunc registers an admin-only compiled `.lyng` function (annotated with `//lyn:admin`
// without `//lyn:route` and without browser JSX callers). Admin-only functions are NEVER exposed
// on public `/_lyn/rpc` and can only be invoked via `/_lyn/admin/api/invoke`.
func RegisterAdminFunc(name string, meta ServerFuncMeta) {
	adminMu.Lock()
	defer adminMu.Unlock()
	meta.Name = name
	if _, exists := adminFuncs[name]; !exists {
		adminFuncOrder = append(adminFuncOrder, name)
	}
	adminFuncs[name] = meta
}

// GetAdminFunc retrieves a registered admin-only `.lyng` function by FQN.
func GetAdminFunc(name string) (ServerFuncMeta, bool) {
	adminMu.RLock()
	defer adminMu.RUnlock()
	m, ok := adminFuncs[name]
	return m, ok
}

// AllAdminFuncs returns all registered admin-only `.lyng` functions in registration order.
func AllAdminFuncs() []ServerFuncMeta {
	adminMu.RLock()
	defer adminMu.RUnlock()
	out := make([]ServerFuncMeta, 0, len(adminFuncOrder))
	for _, n := range adminFuncOrder {
		if m, ok := adminFuncs[n]; ok {
			out = append(out, m)
		}
	}
	return out
}

// ResetAdmin clears programmatically registered admin groups, handlers, and admin-only functions (for tests).
func ResetAdmin() {
	adminMu.Lock()
	adminGroups = map[string]AdminGroupConfig{}
	adminRegistered = map[string]AdminRegisteredItem{}
	adminRegOrder = nil
	adminFuncs = map[string]ServerFuncMeta{}
	adminFuncOrder = nil
	adminMu.Unlock()
}

// BoolPtr is a convenience helper returning a pointer to b (for AdminMeta.AutoLoad / AdminField.Required).
func BoolPtr(b bool) *bool { return &b }

// IntPtr is a convenience helper returning a pointer to n (for AdminMeta.GroupOrder).
func IntPtr(n int) *int { return &n }
