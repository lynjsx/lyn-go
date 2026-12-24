package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/config"
	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/scaffold"
)

const crudUsage = "Usage: lyn make:crud <Model> [dir] [--fields=title:string,price:float:nullable,status:enum(open|closed)] [--ability=<name> | --public] [--force]"

// runMakeCrud reads the arguments of `lyn make:crud`, and the table's columns when there are no --fields.
func runMakeCrud(args []string, stdout, stderr io.Writer) int {
	var names []string
	var opt scaffold.CrudOptions
	fields, hasFields, auth := "", false, false
	var more []string
	for i := 0; i < len(args); i++ {
		if v, next, ok := parseFlagValue(args, i, "--fields"); ok {
			fields, hasFields, i = v, true, next
		} else if v, next, ok := parseFlagValue(args, i, "--ability"); ok {
			opt.Ability, i = v, next
		} else if args[i] == "--public" {
			opt.Public = true
		} else if args[i] == "--auth" { // (what it does anyway)
			auth = true
		} else if args[i] == "--force" {
			opt.Force = true
		} else if strings.Contains(args[i], ":") && len(names) > 0 && !filepath.IsAbs(args[i]) { // name:string price:float
			more = append(more, args[i])
		} else {
			names = append(names, args[i])
		}
	}
	if len(names) == 0 || len(names) > 2 {
		fmt.Fprintln(stderr, crudUsage)
		return 1
	}
	if len(more) > 0 {
		if fields != "" {
			more = append([]string{fields}, more...)
		}
		fields, hasFields = strings.Join(more, ","), true
	}
	fail := func(err error) int { return failWith(stderr, err) }
	if auth && opt.Public {
		return fail(errors.New("--auth and --public exclude each other"))
	}
	dir, err := appFolder(firstPositional(names[1:], "."))
	if err != nil {
		return fail(err)
	}
	if err := scaffold.CheckModel(names[0]); err != nil {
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
		fmt.Fprintf(stdout, "Created migration: %s\n", res.Migration)
	}
	fmt.Fprint(stdout, "Next:\n")
	run := lynHere(dir)
	if res.Migration != "" {
		if cfg, _ := lyn.ReadProjectConfig(filepath.Join(dir, "lyn.json")); needsSQLite(dir, cfg) {
			for _, step := range db.SQLiteSteps(cfg.Bootstrap) {
				fmt.Fprintf(stdout, "  %s\n", step)
			}
		}
		fmt.Fprintf(stdout, "  %s migrate\n", run)
	}
	fmt.Fprintf(stdout, "  %s serve\nThen open %s%s\n%s\n", run, appAddress(dir), res.Route, crudWayIn(dir, res, opt.Public))
	return 0
}

// needsSQLite reports whether the app's database is a SQLite file and nothing in its go.mod is a driver for it.
func needsSQLite(dir string, cfg lyn.ProjectConfig) bool {
	mod, _ := os.ReadFile(filepath.Join(dir, "go.mod"))
	env, _ := os.ReadFile(filepath.Join(dir, ".env")) // a DB_DRIVER there names another database
	return cfg.Database != "" && config.ParseEnv(string(env))["DB_DRIVER"] == "" && !strings.Contains(string(mod), "sqlite")
}
