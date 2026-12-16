package compiler

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/lynjsx/lyn-go/lyn"
)

func (e *goFileEmitter) wrapWithPermissionGuard(nodeGo string, permAttr *JsxAttributeNode, st *compEmitState) (string, error) {
	var permExpr string
	switch permAttr.Kind {
	case JsxAttrString:
		permExpr = strconv.Quote(permAttr.Value)
	case JsxAttrExpr:
		var err error
		permExpr, err = DesugarGoExpr(permAttr.Value, false, func(id int) (string, error) {
			return e.emitGoJSX(e.unit.Extracted.Trees[id], st)
		})
		if err != nil {
			return "", NewError(e.unit.File, e.unit.Original, permAttr.ExprOffset, "invalid permission expression: "+err.Error())
		}
	default:
		return nodeGo, nil
	}
	checker := "__lyn.IsAllowed"
	if st == nil || st.comp == nil {
		checker = "lyn.IsAllowed"
	}
	return fmt.Sprintf("func() lyn.Node { if !%s(%s) { return nil }; return %s }()", checker, permExpr, nodeGo), nil
}

// rewritePermCalls rewrites bare `isAllowed(...)`, `is_allowed(...)`, and `lyn.IsAllowed(...)`
// inside a component body to `__lyn.IsAllowed(...)`, skipping strings, comments, and member accesses.
func rewritePermCalls(src string) string {
	var out strings.Builder
	n := len(src)
	i := 0
	for i < n {
		ch := src[i]
		// Line comment
		if ch == '/' && i+1 < n && src[i+1] == '/' {
			nl := strings.IndexByte(src[i:], '\n')
			if nl < 0 {
				out.WriteString(src[i:])
				break
			}
			out.WriteString(src[i : i+nl+1])
			i += nl + 1
			continue
		}
		// Block comment
		if ch == '/' && i+1 < n && src[i+1] == '*' {
			end := strings.Index(src[i+2:], "*/")
			if end < 0 {
				out.WriteString(src[i:])
				break
			}
			out.WriteString(src[i : i+2+end+2])
			i += 2 + end + 2
			continue
		}
		// String / rune / raw string literals
		if ch == '"' || ch == '\'' || ch == '`' {
			j := i + 1
			for j < n && src[j] != ch {
				if ch != '`' && src[j] == '\\' && j+1 < n {
					j += 2
					continue
				}
				j++
			}
			if j < n {
				j++
			}
			out.WriteString(src[i:j])
			i = j
			continue
		}

		// Match `lyn.IsAllowed(`
		if strings.HasPrefix(src[i:], "lyn.IsAllowed(") && (i == 0 || (!isIdentPart(src[i-1]) && src[i-1] != '.')) {
			out.WriteString("__lyn.IsAllowed(")
			i += len("lyn.IsAllowed(")
			continue
		}
		// Match bare `isAllowed(` or `is_allowed(`
		if strings.HasPrefix(src[i:], "isAllowed(") && (i == 0 || (!isIdentPart(src[i-1]) && src[i-1] != '.')) {
			out.WriteString("__lyn.IsAllowed(")
			i += len("isAllowed(")
			continue
		}
		if strings.HasPrefix(src[i:], "is_allowed(") && (i == 0 || (!isIdentPart(src[i-1]) && src[i-1] != '.')) {
			out.WriteString("__lyn.IsAllowed(")
			i += len("is_allowed(")
			continue
		}

		out.WriteByte(ch)
		i++
	}
	return out.String()
}

func emitPermissionMetaLiteral(p lyn.PermissionMeta) string {
	var parts []string
	parts = append(parts, fmt.Sprintf("Key: %q", p.Key))
	if p.Label != "" {
		parts = append(parts, fmt.Sprintf("Label: %q", p.Label))
	}
	if p.Group != "" {
		parts = append(parts, fmt.Sprintf("Group: %q", p.Group))
	}
	if p.Description != "" {
		parts = append(parts, fmt.Sprintf("Description: %q", p.Description))
	}
	if p.Fallback != "" {
		parts = append(parts, fmt.Sprintf("Fallback: %q", p.Fallback))
	}
	parts = append(parts, fmt.Sprintf("Enforce: %v", p.Enforce))
	if p.SourceFile != "" {
		parts = append(parts, fmt.Sprintf("SourceFile: %q", p.SourceFile))
	}
	if p.Component != "" {
		parts = append(parts, fmt.Sprintf("Component: %q", p.Component))
	}
	if p.Kind != "" {
		parts = append(parts, fmt.Sprintf("Kind: %q", p.Kind))
	}
	return "lyn.PermissionMeta{" + strings.Join(parts, ", ") + "}"
}

func emitPermissionsSliceLiteral(perms []lyn.PermissionMeta) string {
	items := make([]string, len(perms))
	for i, p := range perms {
		items[i] = emitPermissionMetaLiteral(p)
	}
	return "[]lyn.PermissionMeta{" + strings.Join(items, ", ") + "}"
}

func emitAdminMetaLiteral(m *lyn.AdminMeta) string {
	if m == nil {
		return "nil"
	}
	var parts []string
	if m.Group != "" {
		parts = append(parts, fmt.Sprintf("Group: %q", m.Group))
	}
	if m.Type != "" {
		parts = append(parts, fmt.Sprintf("Type: %q", m.Type))
	}
	if m.Title != "" {
		parts = append(parts, fmt.Sprintf("Title: %q", m.Title))
	}
	if m.Description != "" {
		parts = append(parts, fmt.Sprintf("Description: %q", m.Description))
	}
	if m.Icon != "" {
		parts = append(parts, fmt.Sprintf("Icon: %q", m.Icon))
	}
	if m.Order != 0 {
		parts = append(parts, fmt.Sprintf("Order: %d", m.Order))
	}
	if m.GroupOrder != nil {
		parts = append(parts, fmt.Sprintf("GroupOrder: lyn.IntPtr(%d)", *m.GroupOrder))
	}
	if m.Ability != "" {
		parts = append(parts, fmt.Sprintf("Ability: %q", m.Ability))
	}
	if len(m.Columns) > 0 {
		q := make([]string, len(m.Columns))
		for i, c := range m.Columns {
			q[i] = strconv.Quote(c)
		}
		parts = append(parts, fmt.Sprintf("Columns: []string{%s}", strings.Join(q, ", ")))
	}
	if m.Confirm != "" {
		parts = append(parts, fmt.Sprintf("Confirm: %q", m.Confirm))
	}
	if m.Danger {
		parts = append(parts, "Danger: true")
	}
	if m.AutoLoad != nil {
		parts = append(parts, fmt.Sprintf("AutoLoad: lyn.BoolPtr(%v)", *m.AutoLoad))
	}
	if m.SubmitLabel != "" {
		parts = append(parts, fmt.Sprintf("SubmitLabel: %q", m.SubmitLabel))
	}
	if m.Hidden {
		parts = append(parts, "Hidden: true")
	}
	if len(m.Fields) > 0 {
		keys := make([]string, 0, len(m.Fields))
		for k := range m.Fields {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		fParts := make([]string, 0, len(keys))
		for _, k := range keys {
			fParts = append(fParts, fmt.Sprintf("%q: %s", k, emitAdminFieldLiteral(m.Fields[k])))
		}
		parts = append(parts, fmt.Sprintf("Fields: map[string]lyn.AdminField{%s}", strings.Join(fParts, ", ")))
	}
	return "&lyn.AdminMeta{" + strings.Join(parts, ", ") + "}"
}

func emitAdminFieldLiteral(f lyn.AdminField) string {
	var parts []string
	if f.Type != "" {
		parts = append(parts, fmt.Sprintf("Type: %q", f.Type))
	}
	if f.Label != "" {
		parts = append(parts, fmt.Sprintf("Label: %q", f.Label))
	}
	if len(f.Options) > 0 {
		opts := make([]string, len(f.Options))
		for i, o := range f.Options {
			opts[i] = fmt.Sprintf("{Value: %q, Label: %q}", o.Value, o.Label)
		}
		parts = append(parts, fmt.Sprintf("Options: []lyn.AdminOption{%s}", strings.Join(opts, ", ")))
	}
	if f.Placeholder != "" {
		parts = append(parts, fmt.Sprintf("Placeholder: %q", f.Placeholder))
	}
	if f.Help != "" {
		parts = append(parts, fmt.Sprintf("Help: %q", f.Help))
	}
	if f.HasDefault {
		parts = append(parts, fmt.Sprintf("Default: %#v, HasDefault: true", f.Default))
	}
	if f.Required != nil {
		parts = append(parts, fmt.Sprintf("Required: lyn.BoolPtr(%v)", *f.Required))
	}
	if f.Min != nil {
		parts = append(parts, fmt.Sprintf("Min: %#v", f.Min))
	}
	if f.Max != nil {
		parts = append(parts, fmt.Sprintf("Max: %#v", f.Max))
	}
	if f.Step != nil {
		parts = append(parts, fmt.Sprintf("Step: %#v", f.Step))
	}
	if f.Rows > 0 {
		parts = append(parts, fmt.Sprintf("Rows: %d", f.Rows))
	}
	return "lyn.AdminField{" + strings.Join(parts, ", ") + "}"
}
