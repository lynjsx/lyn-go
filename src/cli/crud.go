package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/lynjsx/lyn-go/src/scaffold"
)

const crudUsage = "Usage: lyn make:crud <Model> [dir] [--fields=title:string,price:float:nullable,status:enum(open|closed)] [--ability=<name> | --public] [--force]"

// runMakeCrud reads the arguments of `lyn make:crud`, and the table's columns when there are no --fields.
func runMakeCrud(args []string, stdout, stderr io.Writer) int {
	var names []string
	var opt scaffold.CrudOptions
	fields, hasFields := "", false
	for i := 0; i < len(args); i++ {
		if v, next, ok := parseFlagValue(args, i, "--fields"); ok {
			fields, hasFields, i = v, true, next
		} else if v, next, ok := parseFlagValue(args, i, "--ability"); ok {
			opt.Ability, i = v, next
		} else if args[i] == "--public" {
			opt.Public = true
		} else if args[i] == "--force" {
			opt.Force = true
		} else if strings.HasPrefix(args[i], "-") {
			fmt.Fprintf(stderr, "Error: unknown option %s\n%s\n", args[i], crudUsage)
			return 1
		} else {
			names = append(names, args[i])
		}
	}
	if len(names) == 0 || len(names) > 2 {
		fmt.Fprintln(stderr, crudUsage)
		return 1
	}
	dir := firstPositional(names[1:], ".")
	fail := func(err error) int {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	err := scaffold.CheckModel(names[0])
	if err != nil {
		return fail(err)
	}
	if hasFields {
		if opt.Fields, err = scaffold.ParseCrudFields(fields); err != nil {
			return fail(err)
		}
		if len(opt.Fields) == 0 {
			return fail(errors.New("--fields is empty: name at least one, e.g. --fields=title:string"))
		}
	} else {
		tmp, err := os.MkdirTemp("", "lyn-crud-")
		if err != nil {
			return fail(err)
		}
		defer os.RemoveAll(tmp)
		out := filepath.Join(tmp, "columns.json")
		if code := runInApp("db:columns", []string{"--out=" + out, "--app=" + dir, scaffold.TableName(names[0])}, stdout, stderr); code != 0 {
			return code
		}
		b, err := os.ReadFile(out)
		if err == nil {
			err = json.Unmarshal(b, &opt.Columns)
		}
		if err != nil {
			return fail(err)
		}
	}
	res, err := scaffold.Crud(dir, names[0], opt)
	if err != nil {
		return fail(err)
	}
	fmt.Fprintf(stdout, "Created page: %s\n", res.Page)
	if len(res.LeftOut) > 0 {
		fmt.Fprintf(stdout, "Left out: %s (secrets, rights, or names Go can't use)\n", strings.Join(res.LeftOut, ", "))
	}
	if res.Migration != "" {
		fmt.Fprintf(stdout, "Created migration: %s\nNext: run `lyn migrate`, then open %s\n", res.Migration, res.Route)
	} else {
		fmt.Fprintf(stdout, "Next: open %s\n", res.Route)
	}
	if opt.Public {
		fmt.Fprintln(stdout, "Careful: with --public anyone can read, change and delete these rows.")
	} else {
		fmt.Fprintln(stdout, "Visitors have to be signed in (docs/auth.md).")
	}
	return 0
}
