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
	"time"

	"github.com/lynjsx/lyn-go/src/compiler"
	"github.com/lynjsx/lyn-go/src/dev"
	"github.com/lynjsx/lyn-go/src/lsp"
	"github.com/lynjsx/lyn-go/src/queue"
	"github.com/lynjsx/lyn-go/src/schedule"
	"github.com/lynjsx/lyn-go/src/service"
	"github.com/lynjsx/lyn-go/src/ui"
)

var (
	lspIn            io.Reader = os.Stdin
	newSignalContext           = func() (context.Context, context.CancelFunc) {
		return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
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

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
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

	switch cmd {
	case "new":
		if len(rest) == 0 {
			fmt.Fprintln(stderr, "Usage: lyn new <dir> [--minimal|--api|--saas]")
			return 1
		}
		dir := rest[0]
		preset := "default"
		force := false
		for i := 1; i < len(rest); i++ {
			if v, next, ok := parseFlagValue(rest, i, "--preset"); ok {
				preset = v
				i = next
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
		if err := ScaffoldApp(dir, preset, ScaffoldOptions{Force: force}); err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		req, ok := lynGoRequirement()
		tidyFailed := false
		if ok && !strings.Contains(req, "\nreplace ") {
			// A downloaded lyn-go needs its checksums in go.sum before the app can build.
			if err := goModTidy(dir); err != nil {
				fmt.Fprintf(stderr, "Warning: go mod tidy failed (%v); run it yourself before lyn serve.\n", err)
				tidyFailed = true
			}
		}
		fmt.Fprintf(stdout, "Created Lyn-Go app in %s\nNext:\n  cd %s\n", dir, dir)
		if !ok {
			// This lyn binary can't tell which lyn-go it belongs to: let the go command pick the newest.
			fmt.Fprintf(stdout, "  go get %s@latest\n", lynGoModule)
		} else if tidyFailed {
			fmt.Fprintln(stdout, "  go mod tidy")
		}
		fmt.Fprintln(stdout, "  lyn serve")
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
		res, err := safeCompileProject(target, false)
		if err != nil && res == nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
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
			fmt.Fprintf(stdout, "Compiled %d .lyng file(s) into %s\n", len(res.Compiled), res.OverlayPath)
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
		res, err := safeCompileProject(target, true)
		if res != nil && len(res.Errors) > 0 {
			return PrintCheck(stderr, res, "text")
		}
		if err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		absDir, _ := filepath.Abs(target)
		if outBin == "" {
			outBin = filepath.Join(absDir, "dist", filepath.Base(absDir))
		}
		_ = os.MkdirAll(filepath.Dir(outBin), 0o755)
		buildArgs := []string{"build", "-ldflags=-s -w"}
		if res.OverlayPath != "" {
			buildArgs = append(buildArgs, "-overlay="+res.OverlayPath)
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
		fmt.Fprintf(stdout, "Built single binary: %s (%d .lyng file(s))\n", outBin, len(res.Compiled))
		return 0

	case "serve":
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
			} else if rest[i] == "--split" {
				opts.Split = true
			} else if !strings.HasPrefix(rest[i], "-") {
				opts.Target = rest[i]
			}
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

	case "queue:status":
		return runQueueStatus(rest, stdout)

	case "queue:failed":
		return runQueueFailed(rest, stdout, stderr)

	case "queue:retry":
		return runQueueRetry(rest, stdout, stderr)

	case "queue:work":
		return runQueueWork(rest, stdout, stderr)

	case "schedule:list":
		return runScheduleList(rest, stdout)

	case "schedule:run":
		return runScheduleRun(stdout, stderr)

	case "schedule:work":
		return runScheduleWork(stdout)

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
			if !d.IsDir() && (strings.HasSuffix(d.Name(), "_lyn.go") || d.Name() == "lyn_app_gen.go") {
				_ = os.Remove(p)
				removed++
			}
			return nil
		})
		fmt.Fprintf(stdout, "Cleared %d generated artifact(s) in %s\n", removed, target)
		return 0

	case "make":
		if len(rest) == 0 {
			fmt.Fprintln(stderr, "Usage: lyn make <Folder/Name> [dir] [--island]")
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
		dir := firstPositional(rest[1:], ".")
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
		dir := firstPositional(rest[1:], ".")
		so := ScaffoldOptions{Force: hasFlag(rest[1:], "--force")}
		var (
			p   string
			err error
		)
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

	case "ui:list":
		fmt.Fprintln(stdout, "Built-in Lyn-Go UI Kit Components:")
		for _, c := range ui.Catalog() {
			fmt.Fprintf(stdout, "  %-14s %-12s %s\n", c.Name, "["+c.Category+"]", c.Description)
		}
		return 0

	case "ui:add":
		if len(rest) == 0 {
			fmt.Fprintln(stderr, "Usage: lyn ui:add <Name> [dir]")
			return 1
		}
		name := rest[0]
		dir := "."
		if len(rest) > 1 && !strings.HasPrefix(rest[1], "-") {
			dir = rest[1]
		}
		p, err := ui.Add(name, dir, ui.InstallOptions{Force: hasFlag(rest, "--force")})
		if err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "Installed UI component: %s\n", p)
		return 0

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
		dir := "."
		if len(rest) > 1 && !strings.HasPrefix(rest[1], "-") {
			dir = rest[1]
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
		fmt.Fprintf(stderr, "Unknown command %q\n\n", cmd)
		printUsage(stderr)
		return 1
	}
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

func runQueueStatus(args []string, stdout io.Writer) int {
	asJSON := false
	for _, a := range args {
		if a == "--json" {
			asJSON = true
		}
	}
	stats := queue.Default.Stats(context.Background())
	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(stats)
		return 0
	}
	fmt.Fprintln(stdout, "Lyn Queue Status:")
	fmt.Fprintf(stdout, "  Pending:          %d\n", stats.Pending)
	fmt.Fprintf(stdout, "  Delayed:          %d\n", stats.Delayed)
	fmt.Fprintf(stdout, "  Failed:           %d\n", stats.Failed)
	fmt.Fprintf(stdout, "  Tracked Progress: %d\n", stats.TrackedProgress)
	return 0
}

func runQueueFailed(args []string, stdout, stderr io.Writer) int {
	asJSON := false
	for _, a := range args {
		if a == "--json" {
			asJSON = true
		}
	}
	failed, err := queue.Default.Driver().Failed(context.Background())
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	if asJSON {
		if failed == nil {
			failed = []queue.FailedJob{}
		}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(failed)
		return 0
	}
	if len(failed) == 0 {
		fmt.Fprintln(stdout, "No failed jobs.")
		return 0
	}
	for _, f := range failed {
		fmt.Fprintf(stdout, "  %-20s [%-10s] %-24s %s\n", f.ID, f.Queue, f.Name, f.Error)
	}
	return 0
}

func runQueueRetry(args []string, stdout, stderr io.Writer) int {
	retryAll := false
	targetID := ""
	for _, a := range args {
		if a == "--all" || a == "all" {
			retryAll = true
		} else if !strings.HasPrefix(a, "-") && targetID == "" {
			targetID = a
		}
	}
	if !retryAll && targetID == "" {
		fmt.Fprintln(stderr, "Usage: lyn queue:retry [--all|<id>]")
		return 1
	}

	ctx := context.Background()
	drv := queue.Default.Driver()
	if retryAll {
		failed, err := drv.Failed(ctx)
		if err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		count := 0
		for _, fj := range failed {
			if err := drv.RetryFailed(ctx, fj.ID); err != nil {
				fmt.Fprintf(stderr, "Error retrying %s: %v\n", fj.ID, err)
				return 1
			}
			count++
		}
		fmt.Fprintf(stdout, "Re-queued %d failed job(s).\n", count)
		return 0
	}

	if err := drv.RetryFailed(ctx, targetID); err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "Re-queued failed job %s.\n", targetID)
	return 0
}

func runQueueWork(args []string, stdout, stderr io.Writer) int {
	queueArg := "default"
	stopWhenEmpty := false
	for i := 0; i < len(args); i++ {
		if v, next, ok := parseFlagValue(args, i, "--queue"); ok {
			queueArg = v
			i = next
		} else if args[i] == "--stop-when-empty" {
			stopWhenEmpty = true
		}
	}

	var queues []string
	for _, part := range strings.Split(queueArg, ",") {
		if q := strings.TrimSpace(part); q != "" {
			queues = append(queues, q)
		}
	}
	if len(queues) == 0 {
		queues = []string{"default"}
	}

	if stopWhenEmpty {
		ctx := context.Background()
		processed := 0
		for {
			didWork := false
			for _, q := range queues {
				ok, err := queue.Default.ProcessNext(ctx, q)
				if err != nil {
					fmt.Fprintf(stderr, "[queue:%s] job error: %v\n", q, err)
				}
				if ok {
					processed++
					didWork = true
				}
			}
			if !didWork {
				break
			}
		}
		fmt.Fprintf(stdout, "Processed %d job(s) on queue(s): %s.\n", processed, strings.Join(queues, ","))
		return 0
	}

	ctx, stop := newSignalContext()
	defer stop()
	fmt.Fprintf(stdout, "Starting Lyn queue worker on queue(s): %s...\n", strings.Join(queues, ","))
	w := &queue.Worker{
		Manager:     queue.Default,
		Queues:      queues,
		Concurrency: 1,
	}
	w.Start(ctx)
	return 0
}

func runScheduleList(args []string, stdout io.Writer) int {
	asJSON := false
	for _, a := range args {
		if a == "--json" {
			asJSON = true
		}
	}
	tasks := schedule.Default.Tasks()
	if asJSON {
		type taskOut struct {
			Name        string `json:"name"`
			Expr        string `json:"expr"`
			Description string `json:"description,omitempty"`
			NoOverlap   bool   `json:"noOverlap"`
			LastError   string `json:"lastError,omitempty"`
			ConfigError string `json:"configError,omitempty"`
		}
		out := make([]taskOut, 0, len(tasks))
		for _, t := range tasks {
			out = append(out, taskOut{
				Name:        t.Name,
				Expr:        t.Expr,
				Description: t.Description,
				NoOverlap:   t.NoOverlap,
				LastError:   t.LastError,
				ConfigError: errString(t.Err()),
			})
		}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(out)
		return 0
	}
	if len(tasks) == 0 {
		fmt.Fprintln(stdout, "No scheduled tasks registered.")
		return 0
	}
	for _, t := range tasks {
		lock := ""
		if t.NoOverlap {
			lock = " [no-overlap]"
		}
		desc := ""
		if t.Description != "" {
			desc = " — " + t.Description
		}
		invalid := ""
		if err := t.Err(); err != nil {
			invalid = " [DISABLED: " + err.Error() + "]"
		}
		fmt.Fprintf(stdout, "  %-15s %-22s%s%s%s\n", t.Expr, t.Name, lock, desc, invalid)
	}
	return 0
}

func runScheduleRun(stdout, stderr io.Writer) int {
	now := time.Now()
	tasks := schedule.Default.Tasks()
	var dueNames []string
	for _, t := range tasks {
		if t.IsDue(now) {
			dueNames = append(dueNames, t.Name)
		}
	}
	if len(dueNames) == 0 {
		fmt.Fprintln(stdout, "No scheduled tasks are due.")
		return 0
	}
	errs := schedule.Default.RunDue(context.Background(), now)
	for _, name := range dueNames {
		if err, failed := errs[name]; failed {
			fmt.Fprintf(stderr, "[FAIL] %s: %v\n", name, err)
		} else {
			fmt.Fprintf(stdout, "[OK]   %s\n", name)
		}
	}
	if len(errs) > 0 {
		return 1
	}
	return 0
}

func runScheduleWork(stdout io.Writer) int {
	ctx, stop := newSignalContext()
	defer stop()
	fmt.Fprintln(stdout, "Starting Lyn scheduler...")
	schedule.Default.Start(ctx)
	return 0
}

func printUsage(w io.Writer) {
	fmt.Fprint(w, `Lyn-Go — Interactive web apps in plain Go with JSX (.lyng).

Usage:
  lyn version                                 Print the Lyn-Go version (also --version, -v)
  lyn new <dir> [--minimal|--api|--saas] [--force]
                                              Scaffold a new Lyn-Go project (never overwrites without --force)
  lyn serve [target] [--host=] [--port=] [--split] [--replicas=N] [--service=name]
                                              Dev server with live HMR, split cluster & Lyn Studio (/_lyn/studio)
  lyn split:plan [target] [--replicas=N] [--port=P] [--json]
                                              Show discovered //lyn:service workers & LYN_SPLIT_SERVICES plan
  lyn lsp                                     Start built-in LSP 3.17 JSON-RPC 2.0 language server over stdio
  lyn check [target] [--format=text|github|json] Check all .lyng files for errors
  lyn list [target] [--json]                  List pages, JSON endpoints, components, and RPCs
  lyn compile <file.lyng|dir> [--out-go=] [--out-js=] Compile .lyng source to Go + JS
  lyn build [target] [--out=<bin>]            Compile .lyng files and build a single Go binary
  lyn test [go test flags] [packages]         Compile, then go test with the overlay (-cover and -coverprofile work)
  lyn cover -func=<profile> | -html=<profile> [-o file.html]
                                              Coverage report by function or as HTML, with .lyng files and lines
  lyn clear [target]                          Remove .lyn-cache and any generated artifacts
  lyn queue:status [--json]                   Show queue depth, delayed, failed, and progress counts
  lyn queue:failed [--json]                   List dead-lettered failed queue jobs
  lyn queue:retry [--all|<id>]                Re-queue failed job(s) back onto the pending queue
  lyn queue:work [--queue=a,b] [--stop-when-empty] Run background queue worker(s)
  lyn schedule:list [--json]                  List registered scheduled cron tasks
  lyn schedule:run                            Run all scheduled tasks due right now
  lyn schedule:work                           Start foreground cron scheduler loop
  lyn make <Folder/Name> [dir] [--island]     Generate a new .lyng component (make* commands accept --force)
  lyn make:model <Name> [dir]                 Generate a Go model & Repo[T]
  lyn make:migration <name> [dir]             Generate a new SQL migration
  lyn make:seeder <Name> [dir]                Generate a database seeder
  lyn make:job <Name> [dir]                   Generate a background queue job
  lyn make:workflow <Name> [dir]              Generate a durable step-journaled workflow
  lyn make:mail <Name> [dir]                  Generate a mailer helper
  lyn ui:list                                 List built-in shareable UI Kit components
  lyn ui:add <Name> [dir]                     Install a built-in UI component into ui/components/
  lyn ui:export <file.lyng> <out.lyn-ui.json> Package a .lyng component into a portable bundle
  lyn ui:install <bundle.lyn-ui.json> [dir]   Install a .lyn-ui.json component bundle
`)
}
