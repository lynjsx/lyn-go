package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"github.com/lynjsx/lyn-go/internal/source"
	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/compiler"
	"github.com/lynjsx/lyn-go/src/dev"
	"github.com/lynjsx/lyn-go/src/lsp"
	"github.com/lynjsx/lyn-go/src/service"
	"github.com/lynjsx/lyn-go/src/ui"
)

var (
	lspIn            io.Reader = os.Stdin
	newSignalContext           = func() (context.Context, context.CancelFunc) {
		signals := []os.Signal{os.Interrupt, syscall.SIGTERM}
		if !signal.Ignored(syscall.SIGHUP) { // a closed terminal stops it, unless started with nohup
			signals = append(signals, syscall.SIGHUP)
		}
		return signal.NotifyContext(context.Background(), signals...)
	}
)

// parseFlagValue matches either `--flag=value` or space-separated `--flag value` at args[i].
// Returns the extracted value, updated index, and whether the flag matched.
func parseFlagValue(args []string, i int, flag string) (string, int, bool) {
	a := args[i]
	if strings.HasPrefix(a, flag+"=") {
		return strings.TrimPrefix(a, flag+"="), i, true
	}
	if a == flag && i+1 < len(args) {
		return args[i+1], i + 1, true
	}
	return "", i, false
}

func hasFlag(args []string, flag string) bool {
	for _, a := range args {
		if a == flag {
			return true
		}
	}
	return false
}

func firstPositional(args []string, def string) string {
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			return a
		}
	}
	return def
}

// Run executes the Lyn Go CLI and returns the process exit code.
func Run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		printUsage(stdout)
		return 0
	}
	if args[0] == "version" || args[0] == "--version" || args[0] == "-v" {
		fmt.Fprintln(stdout, versionLine())
		return 0
	}

	cmd := args[0]
	rest := args[1:]
	if name, ok := commandAliases[cmd]; ok {
		cmd = name
	}
	fail := func(err error) int { return failWith(stderr, err) }
	if cmd != "new" || len(rest) > 0 && !strings.HasPrefix(rest[0], "-") { // (lyn new --help shows its usage)
		if err := checkOptions(cmd, rest); err != nil {
			return fail(err)
		}
	}

	switch cmd {
	case "new":
		if len(rest) == 0 || strings.HasPrefix(rest[0], "-") {
			fmt.Fprintln(stderr, "Usage: lyn new <dir> [--minimal|--api|--saas] [--ext=lyng|lgo]")
			return 1
		}
		dir := rest[0]
		preset, ext := "default", ""
		force := false
		for i := 1; i < len(rest); i++ {
			if v, next, ok := parseFlagValue(rest, i, "--preset"); ok {
				preset = v
				i = next
				continue
			}
			if v, next, ok := parseFlagValue(rest, i, "--ext"); ok {
				if ext, i = v, next; ext == "" {
					ext = "." // (no extension is wrong too, not the default)
				}
				continue
			}
			switch rest[i] {
			case "--minimal":
				preset = "minimal"
			case "--api":
				preset = "api"
			case "--saas":
				preset = "saas"
			case "--force":
				force = true
			}
		}
		if err := ScaffoldApp(dir, preset, ScaffoldOptions{Force: force, Extension: ext}); err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		req, ok := lynGoRequirement()
		tidyFailed := false
		if ok && !strings.Contains(req, "\nreplace ") {
			// A downloaded lyn-go needs its checksums in go.sum before the app can build.
			if err := goModTidy(dir); err != nil {
				fmt.Fprintf(stderr, "Warning: go mod tidy failed (%v); run it yourself before you start the app.\n", err)
				tidyFailed = true
			}
		}
		printNext(stdout, dir, preset, ok, tidyFailed)
		return 0

	case "check":
		target := "."
		format := "text"
		for i := 0; i < len(rest); i++ {
			if v, next, ok := parseFlagValue(rest, i, "--format"); ok {
				format = v
				i = next
			} else if !strings.HasPrefix(rest[i], "-") {
				target = rest[i]
			}
		}
		target, err := appFolder(target)
		if err != nil {
			return fail(err)
		}
		res, err := safeCompileProject(target, false)
		if err != nil && res == nil {
			return fail(err)
		}
		if len(res.Errors) == 0 {
			if err := checkTypes(target, res, stderr); err != nil {
				return fail(err)
			}
		}
		return PrintCheck(stdout, res, format)

	case "list":
		target := "."
		asJSON := false
		for _, a := range rest {
			if a == "--json" {
				asJSON = true
			} else if !strings.HasPrefix(a, "-") {
				target = a
			}
		}
		target, err := appFolder(target)
		if err != nil {
			return fail(err)
		}
		res, err := safeCompileProject(target, false)
		if err != nil && res == nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		PrintList(stdout, res, asJSON)
		return 0

	case "compile":
		if len(rest) == 0 {
			fmt.Fprintln(stderr, "Usage: lyn compile <file.lyng|dir> [--out-go=<file>] [--out-js=<file>]")
			return 1
		}
		target := ""
		outGo := ""
		outJS := ""
		for i := 0; i < len(rest); i++ {
			if v, next, ok := parseFlagValue(rest, i, "--out-go"); ok {
				outGo = v
				i = next
			} else if v, next, ok := parseFlagValue(rest, i, "--out-js"); ok {
				outJS = v
				i = next
			} else if !strings.HasPrefix(rest[i], "-") {
				target = rest[i]
			}
		}
		info, err := os.Stat(target)
		if err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		if info.IsDir() {
			res, err := safeCompileProject(target, true)
			if res != nil && len(res.Errors) > 0 {
				return PrintCheck(stderr, res, "text")
			}
			if err != nil {
				fmt.Fprintf(stderr, "Error: %v\n", err)
				return 1
			}
			fmt.Fprintf(stdout, "Compiled %d source file(s) into %s\n", len(res.Compiled), res.OverlayPath)
			return 0
		}
		b, err := os.ReadFile(target)
		if err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		cf, err := safeCompileSingleFile(target, "", string(b))
		if cf != nil && len(cf.Errors) > 0 {
			for _, e := range cf.Errors {
				fmt.Fprintln(stderr, e.Error())
			}
			return 1
		}
		if err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		if outGo != "" {
			// The //line directives name the .lyng file relative to the Go file's directory.
			srcAbs, _ := filepath.Abs(target)
			outAbs, _ := filepath.Abs(outGo)
			code := compiler.RelocateLineDirectives(cf.GoCode, srcAbs, outAbs)
			_ = os.WriteFile(outGo, []byte(code), 0o644)
		} else {
			fmt.Fprintln(stdout, "// === Go ===")
			fmt.Fprintln(stdout, cf.GoCode)
		}
		var allJS strings.Builder
		for name, js := range cf.ComponentJS {
			allJS.WriteString("// " + name + "\n" + js + "\n")
		}
		if outJS != "" {
			_ = os.WriteFile(outJS, []byte(allJS.String()), 0o644)
		} else if allJS.Len() > 0 {
			fmt.Fprintln(stdout, "// === JavaScript ===")
			fmt.Fprintln(stdout, allJS.String())
		}
		return 0

	case "build":
		target := "."
		outBin := ""
		for i := 0; i < len(rest); i++ {
			if v, next, ok := parseFlagValue(rest, i, "--out"); ok {
				outBin = v
				i = next
			} else if !strings.HasPrefix(rest[i], "-") {
				target = rest[i]
			}
		}
		target, err := appFolder(target)
		if err != nil {
			return fail(err)
		}
		res, err := safeCompileProject(target, true)
		if res != nil && len(res.Errors) > 0 {
			return PrintCheck(stderr, res, "text")
		}
		if err != nil {
			return fail(err)
		}
		absDir, _ := filepath.Abs(target)
		if outBin == "" {
			outBin = filepath.Join(absDir, "dist", filepath.Base(absDir))
		}
		_ = os.MkdirAll(filepath.Dir(outBin), 0o755)
		overlay, notes, err := embedFiles(absDir, res)
		if err != nil {
			return fail(err)
		}
		buildArgs := []string{"build", "-ldflags=-s -w -X " + lynGoModule + "/lyn.builtFor=production"}
		if overlay != "" {
			buildArgs = append(buildArgs, "-overlay="+overlay)
		}
		buildArgs = append(buildArgs, "-o", outBin, ".")
		c := exec.Command("go", buildArgs...)
		c.Dir = absDir
		c.Stdout = stdout
		c.Stderr = stderr
		if err := c.Run(); err != nil {
			fmt.Fprintf(stderr, "go build failed: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "Built single binary: %s (%d source file(s))\n", outBin, len(res.Compiled))
		for _, note := range notes {
			fmt.Fprintln(stdout, note)
		}
		return 0

	case "debug":
		// Compile the project and launch Delve with the generated-code overlay, so breakpoints can be set
		// directly on .lyng lines (the generated Go carries //line directives back to the source).
		target := "."
		var dlvArgs []string
		for i := 0; i < len(rest); i++ {
			if rest[i] == "--" {
				dlvArgs = append(dlvArgs, rest[i+1:]...)
				break
			} else if strings.HasPrefix(rest[i], "-") {
				dlvArgs = append(dlvArgs, rest[i])
			} else {
				target = rest[i]
			}
		}
		dlvPath, derr := exec.LookPath("dlv")
		if derr != nil {
			fmt.Fprintln(stderr, "Delve (the Go debugger) is not installed. Install it with:\n    go install github.com/go-delve/delve/cmd/dlv@latest")
			return 1
		}
		res, err := safeCompileProject(target, true)
		if res != nil && len(res.Errors) > 0 {
			return PrintCheck(stderr, res, "text")
		}
		if err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		absDir, _ := filepath.Abs(target)
		dbgArgs := []string{"debug"}
		if res.OverlayPath != "" {
			dbgArgs = append(dbgArgs, "--build-flags=-overlay="+res.OverlayPath)
		}
		dbgArgs = append(dbgArgs, dlvArgs...)
		dbgArgs = append(dbgArgs, ".")
		fmt.Fprintf(stdout, "Launching Delve on the server render. Set breakpoints on .lyng lines, e.g.:\n    (dlv) break ui/pages/index.lyng:11\n    (dlv) continue\nthen open the page in the browser to hit them.\n\n")
		c := exec.Command(dlvPath, dbgArgs...)
		c.Dir = absDir
		c.Stdin = os.Stdin
		c.Stdout = stdout
		c.Stderr = stderr
		if err := c.Run(); err != nil {
			// Delve returns non-zero when the session ends via `quit` with the program running; only report
			// a genuine launch failure.
			if _, isExit := err.(*exec.ExitError); !isExit {
				fmt.Fprintf(stderr, "could not launch dlv: %v\n", err)
				return 1
			}
		}
		return 0

	case "serve":
		opts, err := parseServeOptions(rest)
		if err != nil {
			return fail(err)
		}
		ctx, stop := newSignalContext()
		defer stop()
		if err := dev.Serve(ctx, opts); err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		return 0

	case "lsp":
		return lsp.NewServer().Serve(lspIn, stdout)

	case "split:plan":
		return runSplitPlan(rest, stdout, stderr)

	case "queue:status", "queue:failed", "queue:retry", "queue:work",
		"schedule:list", "schedule:run", "schedule:work",
		"migrate", "migrate:rollback", "migrate:status":
		return runInApp(cmd, rest, stdout, stderr)

	case "clear":
		target := "."
		if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
			target = rest[0]
		}
		removed := 0
		_ = filepath.WalkDir(target, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() && d.Name() == ".lyn-cache" {
				_ = os.RemoveAll(p)
				removed++
				return filepath.SkipDir
			}
			if !d.IsDir() && source.IsGenerated(d.Name()) {
				_ = os.Remove(p)
				removed++
			}
			return nil
		})
		fmt.Fprintf(stdout, "Cleared %d generated artifact(s) in %s\n", removed, target)
		return 0

	case "make:page":
		if len(rest) == 0 || strings.HasPrefix(rest[0], "-") {
			fmt.Fprintln(stderr, "Usage: lyn make:page <Name> [dir]")
			return 1
		}
		dir, err := appFolder(firstPositional(rest[1:], "."))
		if err != nil {
			return fail(err)
		}
		p, address, err := ScaffoldPage(dir, rest[0], ScaffoldOptions{Force: hasFlag(rest[1:], "--force")})
		if err != nil {
			return fail(err)
		}
		fmt.Fprintf(stdout, "Created page: %s\n", p)
		if address != "" {
			fmt.Fprintf(stdout, "Its address: %s%s\n", appAddress(dir), address)
		}
		return 0

	case "make:component":
		if len(rest) == 0 {
			fmt.Fprintln(stderr, "Usage: lyn make:component <Folder/Name> [dir] [--island]")
			return 1
		}
		name := rest[0]
		dir := "."
		island := false
		for _, a := range rest[1:] {
			if a == "--island" {
				island = true
			} else if !strings.HasPrefix(a, "-") {
				dir = a
			}
		}
		dir, err := appFolder(dir)
		if err != nil {
			return fail(err)
		}
		p, err := ScaffoldComponent(dir, name, island, ScaffoldOptions{Force: hasFlag(rest[1:], "--force")})
		if err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "Created component: %s\n", p)
		return 0

	case "make:migration":
		if len(rest) == 0 {
			fmt.Fprintln(stderr, "Usage: lyn make:migration <name> [dir]")
			return 1
		}
		name := rest[0]
		dir, err := appFolder(firstPositional(rest[1:], "."))
		if err != nil {
			return fail(err)
		}
		p, err := ScaffoldMigration(dir, name, ScaffoldOptions{Force: hasFlag(rest[1:], "--force")})
		if err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "Created migration: %s\n", p)
		return 0

	case "make:model", "make:job", "make:workflow", "make:mail", "make:seeder":
		if len(rest) == 0 {
			fmt.Fprintf(stderr, "Usage: lyn %s <Name> [dir]\n", cmd)
			return 1
		}
		name := rest[0]
		dir, err := appFolder(firstPositional(rest[1:], "."))
		if err != nil {
			return fail(err)
		}
		so := ScaffoldOptions{Force: hasFlag(rest[1:], "--force")}
		var p string
		switch cmd {
		case "make:model":
			p, err = ScaffoldModel(dir, name, so)
		case "make:job":
			p, err = ScaffoldJob(dir, name, so)
		case "make:workflow":
			p, err = ScaffoldWorkflow(dir, name, so)
		case "make:mail":
			p, err = ScaffoldMail(dir, name, so)
		case "make:seeder":
			p, err = ScaffoldSeeder(dir, name, so)
		}
		if err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "Created %s: %s\n", strings.TrimPrefix(cmd, "make:"), p)
		return 0

	case "make:crud":
		return runMakeCrud(rest, stdout, stderr)

	case "ui:list":
		fmt.Fprintln(stdout, "Built-in Lyn-Go UI Kit Components:")
		for _, c := range ui.Catalog() {
			fmt.Fprintf(stdout, "  %-14s %-12s %s\n", c.Name, "["+c.Category+"]", c.Description)
		}
		return 0

	case "ui:add":
		if len(rest) == 0 {
			fmt.Fprintln(stderr, "Usage: lyn ui:add <Name>|--all [dir]")
			return 1
		}
		names := []string{rest[0]}
		if hasFlag(rest, "--all") {
			names = names[:0]
			for _, c := range ui.Catalog() {
				names = append(names, c.Name)
			}
		} else {
			rest = rest[1:]
		}
		dir, err := appFolder(firstPositional(rest, "."))
		if err != nil {
			return fail(err)
		}
		code := 0
		for _, name := range names {
			p, err := ui.Add(name, dir, ui.InstallOptions{Force: hasFlag(rest, "--force")})
			if err != nil {
				code = fail(err)
				continue
			}
			fmt.Fprintf(stdout, "Installed UI component: %s\n", p)
		}
		return code

	case "ui:export":
		if len(rest) < 2 {
			fmt.Fprintln(stderr, "Usage: lyn ui:export <component.lyng> <out.lyn-ui.json>")
			return 1
		}
		if err := ui.Export(rest[0], rest[1]); err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "Exported UI bundle: %s\n", rest[1])
		return 0

	case "ui:install":
		if len(rest) == 0 {
			fmt.Fprintln(stderr, "Usage: lyn ui:install <bundle.lyn-ui.json> [dir]")
			return 1
		}
		dir, err := appFolder(firstPositional(rest[1:], "."))
		if err != nil {
			return fail(err)
		}
		p, err := ui.Install(rest[0], dir, ui.InstallOptions{Force: hasFlag(rest, "--force")})
		if err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "Installed UI component from bundle: %s\n", p)
		return 0

	case "tool":
		return runTool(rest, os.Stdin, stdout)
	case "test":
		return runGoTest(rest, stdout, stderr)
	case "cover":
		return runCover(rest, stdout, stderr)
	case "toolexec":
		return runToolexec(rest, stdout, stderr)

	default:
		fmt.Fprintf(stderr, "Unknown command %q. lyn has: %s (see lyn help)\n", cmd, strings.Join(commandNames, " "))
		return 1
	}
}

// parseServeOptions reads `lyn serve`'s flags. Without --port, lyn.json's "port" (default 8080) is used.
func parseServeOptions(rest []string) (dev.ServeOptions, error) {
	opts := dev.ServeOptions{Target: ".", Host: "127.0.0.1", Port: 8080, Hot: true}
	for i := 0; i < len(rest); i++ {
		if v, next, ok := parseFlagValue(rest, i, "--host"); ok {
			opts.Host = v
			i = next
		} else if v, next, ok := parseFlagValue(rest, i, "--port"); ok {
			if p, err := strconv.Atoi(v); err == nil {
				opts.Port = p
			}
			i = next
		} else if v, next, ok := parseFlagValue(rest, i, "--root"); ok {
			opts.RootComp = v
			i = next
		} else if v, next, ok := parseFlagValue(rest, i, "--replicas"); ok {
			if n, err := strconv.Atoi(v); err == nil {
				opts.Replicas = n
			}
			i = next
		} else if v, next, ok := parseFlagValue(rest, i, "--service"); ok {
			opts.Service = v
			i = next
		} else if rest[i] == "--no-hot" {
			opts.Hot = false
		} else if rest[i] == "--reuse" {
			opts.Reuse = true
		} else if rest[i] == "--split" {
			opts.Split = true
		} else if !strings.HasPrefix(rest[i], "-") {
			opts.Target = rest[i]
		}
	}
	target, err := appFolder(opts.Target)
	if err != nil {
		return opts, err
	}
	opts.Target = target
	portSet := false
	for i := range rest {
		if rest[i] == "--port" || strings.HasPrefix(rest[i], "--port=") {
			portSet = true
		}
	}
	if !portSet {
		dir := opts.Target
		if info, err := os.Stat(dir); err == nil && !info.IsDir() {
			dir = filepath.Dir(dir)
		}
		// (another key with a wrong value doesn't take the port away; the app itself reports it)
		if cfg, _ := lyn.ReadProjectConfig(filepath.Join(dir, "lyn.json")); cfg.Port > 0 {
			opts.Port = cfg.Port
		}
	}
	return opts, nil
}

func runSplitPlan(args []string, stdout, stderr io.Writer) int {
	target := "."
	replicas := 1
	port := 8080
	asJSON := false
	for i := 0; i < len(args); i++ {
		if v, next, ok := parseFlagValue(args, i, "--replicas"); ok {
			if n, err := strconv.Atoi(v); err == nil {
				replicas = n
			}
			i = next
		} else if v, next, ok := parseFlagValue(args, i, "--port"); ok {
			if p, err := strconv.Atoi(v); err == nil {
				port = p
			}
			i = next
		} else if args[i] == "--json" {
			asJSON = true
		} else if !strings.HasPrefix(args[i], "-") {
			target = args[i]
		}
	}

	target, err := appFolder(target)
	if err != nil {
		return failWith(stderr, err)
	}
	res, err := safeCompileProject(target, false)
	if err != nil && res == nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}

	svcNames := make([]string, 0, len(res.Services))
	for name := range res.Services {
		svcNames = append(svcNames, name)
	}
	sort.Strings(svcNames)

	plan := service.SplitPlan(svcNames, replicas, port)

	if asJSON {
		out := struct {
			service.SplitPlanResult
			Functions map[string][]string `json:"functions,omitempty"`
		}{
			SplitPlanResult: plan,
			Functions:       res.Services,
		}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(out)
		return 0
	}

	if len(plan.Services) == 0 {
		fmt.Fprintln(stdout, "No //lyn:service server functions found in this project.")
		return 0
	}

	fmt.Fprintf(stdout, "Discovered services (%d):\n", len(plan.Services))
	for _, svc := range plan.Services {
		for _, w := range plan.Workers {
			if w.Service == svc {
				fmt.Fprintf(stdout, "  worker: %s  (%s)\n", w.Command, w.URL)
			}
		}
		fmt.Fprintf(stdout, "  functions (%s): %s\n", svc, strings.Join(res.Services[svc], ", "))
	}
	fmt.Fprintln(stdout, "\nPrimary gateway env:")
	fmt.Fprintf(stdout, "  LYN_SERVICE=%s\n", plan.GatewayEnv["LYN_SERVICE"])
	fmt.Fprintf(stdout, "  LYN_ADDR=%s\n", plan.GatewayEnv["LYN_ADDR"])
	fmt.Fprintf(stdout, "  LYN_SPLIT_SERVICES='%s'\n", plan.SplitServicesJSON)
	return 0
}

func printUsage(w io.Writer) {
	fmt.Fprint(w, `Lyn-Go — Interactive web apps in plain Go with JSX (.lyng).

Usage:
  lyn version                                 Print the Lyn-Go version (also --version, -v)
  lyn new <dir> [--minimal|--api|--saas] [--ext=lgo] [--force]
                                              Scaffold a new Lyn-Go project (never overwrites without --force);
                                              --ext=lgo names its source files .lgo instead of .lyng
  lyn serve [target] [--host=] [--port=] [--reuse] [--split] [--replicas=N] [--service=name]
                                              Dev server with live HMR, split cluster & Lyn Studio (/_lyn/studio); also: dev
  lyn split:plan [target] [--replicas=N] [--port=P] [--json]
                                              Show discovered //lyn:service workers & LYN_SPLIT_SERVICES plan
  lyn lsp                                     Start built-in LSP 3.17 JSON-RPC 2.0 language server over stdio
  lyn check [target] [--format=text|github|json] Check all .lyng files for errors, and the types of the app's Go code
  lyn list [target] [--json]                  List pages, JSON endpoints, components, and RPCs
  lyn compile <file.lyng|dir> [--out-go=] [--out-js=] Compile .lyng source to Go + JS
  lyn build [target] [--out=<bin>]            Compile .lyng files and build a single Go binary, with public/, lyn.json
                                              and the .sql migrations in it; it runs in production by default
  lyn debug [target] [-- dlv args]            Debug the server render in Delve, breakpoints set on .lyng lines
  lyn test [go test flags] [packages]         Compile, then go test with the overlay (-cover and -coverprofile work)
  lyn cover -func=<profile> | -html=<profile> [-o file.html]
                                              Coverage report by function or as HTML, with .lyng files and lines
  lyn clear [target]                          Remove .lyn-cache and any generated artifacts
  lyn queue:work [--queue=a,b] [--concurrency=N] [--stop-when-empty]
                                              Run the app's queued jobs (builds the app and runs its handlers)
  lyn queue:status [--json]                   Show queue depth, delayed, failed, and progress counts
  lyn queue:failed [--json]                   List dead-lettered failed queue jobs
  lyn queue:retry [--all|<id>]                Re-queue failed job(s) back onto the pending queue
  lyn schedule:work                           Run the app's scheduled tasks, every minute
  lyn schedule:run                            Run the tasks due right now, then exit (for system cron)
  lyn schedule:list [--json]                  List the app's scheduled tasks
  lyn migrate [--database=name]               Run pending migrations (database/migrations and db.RegisterMigrations)
  lyn migrate:rollback [--step=N]             Undo the last batch(es) of migrations
  lyn migrate:status [--json]                 List migrations: ran or pending
                                              queue:*, schedule:* and migrate* take --app=<folder>; a built app runs
                                              them too: ./dist/app queue:work
  lyn make:page <Name> [dir]                  Write a page: About is ui/pages/about.lyng, at /about
  lyn make:component <Folder/Name> [dir] [--island]
                                              Generate a new .lyng component (make:* commands accept --force); also: make
  lyn make:model <Name> [dir]                 Generate a Go model & Repo[T]
  lyn make:migration <name> [dir]             Generate a new SQL migration
  lyn make:crud <Model> [dir] [--fields=title:string,done:boolean] [--ability=<name>|--public]
                                              Generate a page to list, edit and delete a table's rows, for people who
                                              are signed in; with fields it writes the table's migration too
  lyn make:seeder <Name> [dir]                Generate a database seeder
  lyn make:job <Name> [dir]                   Generate a background queue job
  lyn make:workflow <Name> [dir]              Generate a durable step-journaled workflow
  lyn make:mail <Name> [dir]                  Generate a mailer helper
  lyn ui:list                                 List built-in shareable UI Kit components
  lyn ui:add <Name>|--all [dir]               Install a built-in UI component, or all of them, into ui/components/
  lyn ui:export <file.lyng> <out.lyn-ui.json> Package a .lyng component into a portable bundle
  lyn ui:install <bundle.lyn-ui.json> [dir]   Install a .lyn-ui.json component bundle
`)
}
