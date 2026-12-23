package dev

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/lynjsx/lyn-go/internal/activity"
	"github.com/lynjsx/lyn-go/internal/localvisitor"
	"github.com/lynjsx/lyn-go/internal/source"
	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/compiler"
	"github.com/lynjsx/lyn-go/src/service"
)

// ServeOptions configures the native Go live-reloading development server (`lyn serve`).
type ServeOptions struct {
	Reuse    bool   // When this project's dev server already has the port, return instead of failing
	Target   string // Directory or single .lyn file
	Host     string
	Port     int
	RootComp string // Root component name when serving a single .lyn file
	Hot      bool
	Split    bool   // Auto-spawn isolated microservice workers for //lyn:service RPCs
	Replicas int    // Number of replicas per split service (default 1)
	Service  string // Run as a single isolated microservice node (LYN_SERVICE=<name>)
	// Listener, when set, is the listener the dev server serves on instead of Host:Port (Serve closes
	// it). Passing a listener bound to port 0 keeps the port reserved from the start, where picking a
	// free port and handing over its number races with every other process that binds ports.
	Listener net.Listener
}

// DevServer runs the native Go hot-reloading gateway:
//   - Serves `/_lyn/hmr` in-process over SSE (never drops browser connections during Go rebuilds)
//   - Compiles `.lyn` files -> builds Go binary -> swaps upstream proxy atomically
//   - Serves live `.lyn`-mapped dev error page on compile errors
type DevServer struct {
	opts       ServeOptions
	projectDir string
	hub        *HMRHub

	mu          sync.RWMutex
	proxy       *httputil.ReverseProxy
	proc        *exec.Cmd
	workers     []*exec.Cmd
	binPath     string
	compileErr  []*compiler.CompileError
	buildErr    string
	proxySecret string
}

type splitWorkerSpec struct {
	Service string
	Replica int
	Addr    string
	URL     string
	Env     []string
}

func generateInternalSecret() string {
	var b [24]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func buildSplitEnv(services []string, replicas, basePort int, secret string) ([]string, []splitWorkerSpec) {
	plan := service.SplitPlan(services, replicas, basePort)
	if len(plan.Services) == 0 {
		return nil, nil
	}
	if strings.TrimSpace(secret) == "" {
		secret = generateInternalSecret()
	}
	gatewayEnv := []string{
		"LYN_SERVICE=gateway",
		"LYN_SPLIT_SERVICES=" + plan.SplitServicesJSON,
		"INTERNAL_SERVICE_KEY=" + secret,
	}
	specs := make([]splitWorkerSpec, 0, len(plan.Workers))
	for _, w := range plan.Workers {
		specs = append(specs, splitWorkerSpec{
			Service: w.Service,
			Replica: w.Replica,
			Addr:    w.Addr,
			URL:     w.URL,
			Env: []string{
				"LYN_SERVICE=" + w.Service,
				"LYN_ADDR=" + w.Addr,
				"INTERNAL_SERVICE_KEY=" + secret,
			},
		})
	}
	return gatewayEnv, specs
}

// Serve launches the dev server and blocks until ctx is canceled.
func Serve(ctx context.Context, opts ServeOptions) error {
	if opts.Listener != nil {
		if tcp, ok := opts.Listener.Addr().(*net.TCPAddr); ok {
			opts.Host, opts.Port = tcp.IP.String(), tcp.Port
		}
	}
	if opts.Host == "" {
		opts.Host = "127.0.0.1"
	}
	if opts.Port == 0 {
		opts.Port = 8080
	}

	absTarget, err := filepath.Abs(opts.Target)
	if err != nil {
		return err
	}
	info, err := os.Stat(absTarget)
	if err != nil {
		if opts.Listener != nil {
			_ = opts.Listener.Close()
		}
		return err
	}

	projDir := absTarget
	if !info.IsDir() {
		// Single `.lyn` file mode: stage into `.lyn-cache/single`
		projDir, err = stageSingleFileProject(absTarget, opts.RootComp)
		if err != nil {
			if opts.Listener != nil {
				_ = opts.Listener.Close()
			}
			return err
		}
	}

	// Take the port before building: a second server must not announce itself, or clean up the binaries of the
	// one that is running, only to find the port taken.
	addr := fmt.Sprintf("%s:%d", opts.Host, opts.Port)
	if opts.Listener == nil {
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			if !errors.Is(err, syscall.EADDRINUSE) {
				return err
			}
			if opts.Reuse && servesProject(addr, projDir) {
				log.Printf("Lyn dev server already running at http://%s", addr)
				return nil
			}
			return fmt.Errorf("%s is already in use by another server: stop it, or choose another port with --port", addr)
		}
		opts.Listener = ln
	}
	defer opts.Listener.Close()

	codeHash, _ := FingerprintFiles(projDir, append([]string{".go"}, source.Extensions...))
	cssHash, _ := FingerprintFiles(projDir, []string{".css"})

	ds := &DevServer{
		opts:        opts,
		projectDir:  projDir,
		hub:         NewHMRHub(codeHash, cssHash),
		proxySecret: generateInternalSecret(),
	}
	if !IsLoopbackListenHost(opts.Host) {
		log.Printf("[lyn] WARNING: dev server bound to non-loopback host %q: anyone who can reach it can use the app. "+
			"Lyn Studio, panic and compile-error details stay restricted to loopback clients.", opts.Host)
	}

	// Studio is in use here: the mails and the runs of tasks are kept from now on (package activity). Mails of yesterday
	// go, also when nobody opens Studio today.
	kept := activity.New(activity.CacheDir(projDir))
	kept.Renew()
	kept.PruneMails()

	// Remove binaries leaked by earlier (crashed) dev sessions, then compile & start
	cleanStaleDevBinaries(filepath.Join(projDir, ".lyn-cache"), "")
	if err := ds.rebuild(false); err != nil {
		log.Printf("[lyn] initial build error (showing dev error page): %v", err)
	}
	defer func() {
		ds.stopChild()
		cleanStaleDevBinaries(filepath.Join(projDir, ".lyn-cache"), "")
	}()

	if opts.Hot {
		go ds.watchLoop(ctx, codeHash, cssHash)
	}

	srv := lyn.HardenServer(&http.Server{Addr: addr, Handler: ds})

	go func() {
		<-ctx.Done()
		_ = srv.Shutdown(context.Background())
	}()

	log.Printf("Lyn dev server running at http://%s (Studio: http://%s/_lyn/studio)", addr, addr)
	log.Printf("Lyn Admin UI:  http://%s/_lyn/admin", addr)
	if err = srv.Serve(opts.Listener); err != nil && err != http.ErrServerClosed {
		return err
	}
	return nil
}

// projectHeader tells `lyn serve --reuse` which project a running dev server serves.
const projectHeader = "X-Lyn-Project"

func projectID(dir string) string {
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	sum := sha256.Sum256([]byte(dir))
	return hex.EncodeToString(sum[:8])
}

// servesProject reports whether the server at addr is the dev server of the project in dir.
func servesProject(addr, dir string) bool {
	client := &http.Client{Timeout: 3 * time.Second}
	res, err := client.Get("http://" + addr + "/_lyn/hmr")
	if err != nil {
		return false
	}
	defer res.Body.Close()
	return res.Header.Get(projectHeader) == projectID(dir)
}

func (ds *DevServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/_lyn/hmr" || strings.HasSuffix(r.URL.Path, "/_lyn/hmr") { // below the app's base path
		// HMR reveals changed file names and build timing: local developer only (loopback
		// peer, loopback/allow-listed Host, same-origin and not cross-site).
		if !IsLocalDevRequest(r) || fetchSite(r) == "cross-site" {
			http.Error(w, "Lyn HMR is only available to the local developer", http.StatusForbidden)
			return
		}
		w.Header().Set(projectHeader, projectID(ds.projectDir))
		ds.hub.ServeHTTP(w, r)
		return
	}

	ds.mu.RLock()
	errs := ds.compileErr
	bErr := ds.buildErr
	proxy := ds.proxy
	ds.mu.RUnlock()

	if (len(errs) > 0 || bErr != "") && !IsLocalDevRequest(r) {
		// Source snippets and compiler output are for the local developer only.
		renderGenericError(w, r, http.StatusServiceUnavailable, "Application is rebuilding; see the dev server console")
		return
	}
	if len(errs) > 0 {
		RenderCompileErrors(w, r, errs, ds.projectDir)
		return
	}
	if bErr != "" {
		RenderErrorPage(w, r, "Go Build Error", "Failed to build Go application", "", 0, bErr, ds.projectDir)
		return
	}
	if proxy == nil {
		http.Error(w, "Lyn backend starting...", http.StatusServiceUnavailable)
		return
	}
	proxy.ServeHTTP(w, r)
}

func (ds *DevServer) watchLoop(ctx context.Context, lastCode, lastCSS string) {
	ticker := time.NewTicker(120 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			codeHash, _ := FingerprintFiles(ds.projectDir, append([]string{".go"}, source.Extensions...))
			cssHash, _ := FingerprintFiles(ds.projectDir, []string{".css"})

			if codeHash == lastCode && cssHash == lastCSS {
				continue
			}

			// 30ms settle debounce for multi-file editor saves
			time.Sleep(30 * time.Millisecond)
			codeHash, _ = FingerprintFiles(ds.projectDir, append([]string{".go"}, source.Extensions...))
			cssHash, _ = FingerprintFiles(ds.projectDir, []string{".css"})

			if codeHash != lastCode {
				t0 := time.Now()
				if err := ds.rebuild(true); err != nil {
					log.Printf("[lyn] rebuild error: %v", err)
				} else {
					log.Printf("[lyn] hot reloaded in %dms", time.Since(t0).Milliseconds())
				}
				lastCode = codeHash
				lastCSS = cssHash
				ds.hub.Broadcast(HMRPayload{
					Code:   codeHash,
					CSS:    cssHash,
					Timing: map[string]float64{"rebuild": float64(time.Since(t0).Milliseconds())},
				})
			} else if cssHash != lastCSS {
				lastCSS = cssHash
				log.Printf("[lyn] CSS updated")
				ds.hub.Broadcast(HMRPayload{Code: codeHash, CSS: cssHash})
			}
		}
	}
}

func (ds *DevServer) rebuild(isReload bool) error {
	res, err := safeCompileProject(ds.projectDir, true)
	if res != nil && len(res.Errors) > 0 {
		ds.mu.Lock()
		ds.compileErr = res.Errors
		ds.buildErr = ""
		ds.mu.Unlock()
		return err
	}
	if err != nil {
		ds.mu.Lock()
		ds.compileErr = nil
		ds.buildErr = err.Error()
		ds.mu.Unlock()
		return err
	}

	cacheDir := filepath.Join(ds.projectDir, ".lyn-cache")
	_ = os.MkdirAll(cacheDir, 0o755)
	binName := "lyn-dev-app"
	if isReload {
		binName = fmt.Sprintf("lyn-dev-app-%d", time.Now().UnixNano())
	}
	binPath := filepath.Join(cacheDir, binName)

	buildArgs := []string{"build"}
	if res.OverlayPath != "" {
		buildArgs = append(buildArgs, "-overlay="+res.OverlayPath)
	}
	buildArgs = append(buildArgs, "-o", binPath, ".")
	buildCmd := exec.Command("go", buildArgs...)
	buildCmd.Dir = ds.projectDir
	out, err := buildCmd.CombinedOutput()
	if err != nil {
		ds.mu.Lock()
		ds.compileErr = nil
		ds.buildErr = string(out)
		ds.mu.Unlock()
		return fmt.Errorf("go build failed: %s", strings.TrimSpace(string(out)))
	}

	extraEnv := []string{
		"LYN_HOT=1",
		EnvDevProxySecret + "=" + ds.devProxySecret(),
	}

	var newWorkers []*exec.Cmd
	if svc := strings.TrimSpace(ds.opts.Service); svc != "" {
		extraEnv = append(extraEnv, "LYN_SERVICE="+svc)
	} else if ds.opts.Split {
		svcNames := make([]string, 0, len(res.Services))
		for name := range res.Services {
			svcNames = append(svcNames, name)
		}
		sort.Strings(svcNames)
		if len(svcNames) == 0 {
			log.Printf("[lyn] --split: no //lyn:service server functions found; running in single-process mode")
		} else {
			// The plan's ports are placeholders: startSplitWorkers gives each worker a port of its own
			gatewayEnv, workerSpecs := buildSplitEnv(svcNames, ds.opts.Replicas, 0, os.Getenv("INTERNAL_SERVICE_KEY"))
			var urls map[string][]string
			newWorkers, urls, err = startSplitWorkers(binPath, ds.projectDir, workerSpecs, 10*time.Second)
			if err != nil {
				return ds.startFailed(err)
			}
			extraEnv = append(extraEnv, withSplitServices(gatewayEnv, urls)...)
		}
	}

	cmd, childAddr, err := startOnFreePort(binPath, ds.projectDir, func(addr string) []string {
		return append([]string{"LYN_ADDR=" + addr}, extraEnv...)
	}, 10*time.Second)
	if err != nil {
		killProcesses(newWorkers...)
		if isReload {
			_ = os.Remove(binPath)
		}
		return ds.startFailed(fmt.Errorf("app %w", err))
	}

	u, _ := url.Parse("http://" + childAddr)
	rp := newDevProxy(u, ds.devProxySecret())

	ds.mu.Lock()
	oldProc := ds.proc
	oldWorkers := ds.workers
	oldBin := ds.binPath
	ds.proc = cmd
	ds.workers = newWorkers
	ds.proxy = rp
	ds.binPath = binPath
	ds.compileErr = nil
	ds.buildErr = ""
	ds.mu.Unlock()

	killProcesses(oldProc)
	killProcesses(oldWorkers...)
	// The old process has exited, so its timestamped binary can go (no leak per hot reload).
	if oldBin != "" && oldBin != binPath {
		_ = os.Remove(oldBin)
	}
	return nil
}

func (ds *DevServer) devProxySecret() string {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	if ds.proxySecret == "" {
		ds.proxySecret = generateInternalSecret()
	}
	return ds.proxySecret
}

// newDevProxy builds the reverse proxy to the child app. Client-supplied attribution headers are always replaced by
// the visitor's address plus the per-process secret, so the child's checks (Studio, the Admin Console, the panic page)
// see the true visitor, not 127.0.0.1.
func newDevProxy(target *url.URL, secret string) *httputil.ReverseProxy {
	return &httputil.ReverseProxy{Rewrite: func(pr *httputil.ProxyRequest) {
		pr.SetURL(target)
		pr.Out.Host = pr.In.Host
		pr.Out.URL.RawQuery = pr.In.URL.RawQuery // as it was sent, `?a;b` too
		// What a proxy or tunnel in front says about the visitor is for the app to see. That includes headers the
		// visitor named in Connection: those are dropped on the way to the next server, and would take the tunnel's
		// X-Forwarded-For with them.
		for name, values := range pr.In.Header {
			if localvisitor.TellsVisitor(name) {
				pr.Out.Header[name] = slices.Clone(values)
			}
		}
		peer, _, err := net.SplitHostPort(pr.In.RemoteAddr)
		if err != nil {
			peer = pr.In.RemoteAddr
		}
		hops := slices.DeleteFunc(slices.Clone(pr.In.Header.Values("X-Forwarded-For")), func(v string) bool { return strings.TrimSpace(v) == "" })
		pr.Out.Header.Set("X-Forwarded-For", strings.Join(append(hops, peer), ", "))
		pr.Out.Header.Set(HeaderDevClient, visitor(pr.In))
		pr.Out.Header.Set(HeaderDevSecret, secret)
	}}
}

// cleanStaleDevBinaries removes hot-reload binaries (lyn-dev-app-*) in cacheDir except keep.
func cleanStaleDevBinaries(cacheDir, keep string) {
	matches, _ := filepath.Glob(filepath.Join(cacheDir, "lyn-dev-app-*"))
	for _, m := range matches {
		if m != keep {
			_ = os.Remove(m)
		}
	}
}

// errPortTaken reports that a child's port was bound by another process before the child could bind it.
var errPortTaken = errors.New("port taken by another process")

// portStartAttempts is how many fresh ports startOnFreePort tries.
const portStartAttempts = 4

// startOnFreePort starts binPath listening on a free loopback port, whose address env turns into the
// child's environment. A free port can only be picked, released and handed to the child, and any
// process may bind it in between: when that happens the child is started again on a fresh port.
func startOnFreePort(binPath, dir string, env func(addr string) []string, timeout time.Duration) (*exec.Cmd, string, error) {
	var lastErr error
	for attempt := 0; attempt < portStartAttempts; attempt++ {
		port, err := pickFreePort()
		if err != nil {
			return nil, "", err
		}
		addr := fmt.Sprintf("127.0.0.1:%d", port)
		cmd, err := startAppProcess(binPath, dir, addr, env(addr), timeout)
		if err == nil {
			return cmd, addr, nil
		}
		if !errors.Is(err, errPortTaken) {
			return nil, "", err
		}
		lastErr = err
		log.Printf("[lyn] %v; retrying on another port", err)
	}
	return nil, "", lastErr
}

// processWaiters maps each child started by startAppProcess to a channel closed once it has exited
// (its one cmd.Wait call has returned).
var processWaiters sync.Map // *exec.Cmd -> chan struct{}

// startAppProcess starts binPath and waits until addr accepts connections. It fails at once, naming
// the binary, when the binary can't be started; with errPortTaken when another process holds addr,
// before the start or because the child exited after losing the race for it; and as soon as the child
// exits without listening, rather than after the whole timeout.
func startAppProcess(binPath, dir, addr string, extraEnv []string, timeout time.Duration) (*exec.Cmd, error) {
	if portInUse(addr) {
		return nil, fmt.Errorf("%s: %w", addr, errPortTaken)
	}
	bindFail := &bindFailWatch{}
	cmd := exec.Command(binPath)
	cmd.Dir = dir
	cmd.Stdout = os.Stdout
	cmd.Stderr = io.MultiWriter(os.Stderr, bindFail)
	cmd.Env = append(append(os.Environ(), extraEnv...), "LYN_DEV_PARENT=stdin", "LYN_CONFIG_NOTICES=off")
	// Never written to: it closes when this process ends, even when killed, and the app then ends too
	// (exitWithDevParent in package lyn). cmd keeps it open until then.
	if _, err := cmd.StdinPipe(); err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	exited := make(chan struct{})
	processWaiters.Store(cmd, exited)
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	if err := waitForChild(addr, exited, timeout); err != nil {
		killProcesses(cmd)
		if errors.Is(err, errChildExited) && (bindFail.failed() || portInUse(addr)) {
			// The child could not bind addr because another process took it first
			return nil, fmt.Errorf("%s: %w", addr, errPortTaken)
		}
		return nil, fmt.Errorf("failed to listen on %s: %w", addr, err)
	}
	return cmd, nil
}

var errChildExited = errors.New("process exited before listening")

// waitForChild waits until addr accepts connections, the child exits, or the timeout passes.
func waitForChild(addr string, exited <-chan struct{}, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		select {
		case <-exited:
			return errChildExited
		default:
		}
		conn, err := net.DialTimeout("tcp", addr, 100*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			select {
			case <-exited: // what answered was another process: the child lost addr and quit
				return errChildExited
			default:
			}
			return nil
		}
		select {
		case <-exited:
			return errChildExited
		case <-time.After(25 * time.Millisecond):
		}
	}
	return fmt.Errorf("timeout waiting for %s", addr)
}

// portInUse reports whether a process is listening on addr.
func portInUse(addr string) bool {
	conn, err := net.DialTimeout("tcp", addr, 100*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// bindFailWatch watches a child's stderr for the error of a bind to an address in use.
type bindFailWatch struct {
	mu   sync.Mutex
	tail []byte
	seen bool
}

var bindInUseMessages = [][]byte{
	[]byte("address already in use"),                // Linux, macOS, BSD
	[]byte("Only one usage of each socket address"), // Windows (WSAEADDRINUSE)
}

func (w *bindFailWatch) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	buf := append(w.tail, p...)
	for _, m := range bindInUseMessages {
		if bytes.Contains(buf, m) {
			w.seen = true
		}
	}
	if keep := 64; len(buf) > keep { // enough to find a message split across writes
		buf = buf[len(buf)-keep:]
	}
	w.tail = append(w.tail[:0], buf...)
	return len(p), nil
}

func (w *bindFailWatch) failed() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.seen
}

// startSplitWorkers starts every worker on a port of its own (the specs' addresses are not used) and
// returns them with the replica URLs of each service, in replica order, for the gateway.
func startSplitWorkers(binPath, dir string, specs []splitWorkerSpec, timeout time.Duration) ([]*exec.Cmd, map[string][]string, error) {
	workers := make([]*exec.Cmd, 0, len(specs))
	urls := make(map[string][]string, len(specs))
	for _, spec := range specs {
		wCmd, addr, err := startOnFreePort(binPath, dir, func(addr string) []string {
			return workerEnv(spec.Env, addr)
		}, timeout)
		if err != nil {
			killProcesses(workers...)
			return nil, nil, fmt.Errorf("split worker %s: %w", spec.Service, err)
		}
		workers = append(workers, wCmd)
		url := fmt.Sprintf("http://%s/_lyn/rpc", addr)
		urls[spec.Service] = append(urls[spec.Service], url)
		log.Printf("[lyn] split worker %s#%d -> %s", spec.Service, spec.Replica, url)
	}
	return workers, urls, nil
}

// workerEnv is env with its LYN_ADDR replaced by addr.
func workerEnv(env []string, addr string) []string {
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		if !strings.HasPrefix(kv, "LYN_ADDR=") {
			out = append(out, kv)
		}
	}
	return append(out, "LYN_ADDR="+addr)
}

// withSplitServices is the gateway environment with LYN_SPLIT_SERVICES pointing at the workers' real URLs.
func withSplitServices(gatewayEnv []string, urls map[string][]string) []string {
	b, _ := json.Marshal(urls)
	out := make([]string, 0, len(gatewayEnv))
	for _, kv := range gatewayEnv {
		if strings.HasPrefix(kv, "LYN_SPLIT_SERVICES=") {
			kv = "LYN_SPLIT_SERVICES=" + string(b)
		}
		out = append(out, kv)
	}
	return out
}

// startFailed makes the error page say that the app was built but didn't start, instead of showing the app from
// before the change or a compile error that is already fixed.
func (ds *DevServer) startFailed(err error) error {
	ds.mu.Lock()
	ds.compileErr = nil
	ds.buildErr = "The app was built, but it didn't start: " + err.Error() + "\nIts own output is in the terminal of lyn serve."
	ds.mu.Unlock()
	return err
}

func (ds *DevServer) stopChild() {
	ds.mu.Lock()
	p := ds.proc
	workers := ds.workers
	ds.proc = nil
	ds.workers = nil
	ds.mu.Unlock()
	killProcesses(p)
	killProcesses(workers...)
}

func killProcesses(procs ...*exec.Cmd) {
	for _, p := range procs {
		if p != nil && p.Process != nil {
			_ = p.Process.Kill()
			if exited, ok := processWaiters.LoadAndDelete(p); ok {
				<-exited.(chan struct{}) // startAppProcess's goroutine waits for it
			} else {
				_, _ = p.Process.Wait()
			}
		}
	}
}

// pickFreePort returns a loopback port that was free a moment ago (a variable for tests).
var pickFreePort = func() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

func waitForTCP(addr string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", addr, 100*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return nil
		}
		time.Sleep(25 * time.Millisecond)
	}
	return fmt.Errorf("timeout waiting for %s", addr)
}

func stageSingleFileProject(lynFile, rootComp string) (string, error) {
	dir := filepath.Dir(lynFile)
	b, err := os.ReadFile(lynFile)
	if err != nil {
		return "", err
	}
	unit, err := safeParseUnit(filepath.Base(lynFile), "single", string(b))
	if err != nil && unit == nil {
		return "", err
	}
	if rootComp == "" && len(unit.Components) > 0 {
		rootComp = unit.Components[0].Name
	}
	stageDir := filepath.Join(dir, ".lyn-cache", "single")
	pagesDir := filepath.Join(stageDir, "ui", "pages")
	_ = os.MkdirAll(pagesDir, 0o755)
	_ = os.WriteFile(filepath.Join(stageDir, "lyn.json"), []byte(`{"sources":{"ui":""},"navigation":"spa"}`), 0o644)
	_ = os.WriteFile(filepath.Join(pagesDir, filepath.Base(lynFile)), b, 0o644)
	mainGo := `package main

import (
	"github.com/lynjsx/lyn-go/src/dev"
	"github.com/lynjsx/lyn-go/lyn"
)

func main() {
	app := lyn.FromConfig("lyn.json")
	if app.Hot {
		dev.NewStudio(".", app)
	}
	app.MustRun()
}
`
	_ = os.WriteFile(filepath.Join(stageDir, "main.go"), []byte(mainGo), 0o644)
	return stageDir, nil
}
