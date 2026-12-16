package dev

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/lyn-framework/lyn-go/src/compiler"
)

func devRepoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot resolve caller path")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

// makeMinimalBuildableApp creates a tiny Lyn-Go project in t.TempDir() that compiles and listens on LYN_ADDR.
func makeMinimalBuildableApp(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "ui", "pages"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "public"), 0o755); err != nil {
		t.Fatal(err)
	}
	goMod := fmt.Sprintf("module devtestapp\n\ngo 1.24\n\nrequire github.com/lyn-framework/lyn-go v0.1.0\n\nreplace github.com/lyn-framework/lyn-go => %s\n", devRepoRoot(t))
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(goMod), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "lyn.json"), []byte(`{"sources":{"ui":""},"cache":".lyn-cache","navigation":"spa"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	mainGo := `package main

import (
	"github.com/lyn-framework/lyn-go/lyn"
)

func main() {
	app := lyn.FromConfig("lyn.json")
	app.MustRun()
}
`
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(mainGo), 0o644); err != nil {
		t.Fatal(err)
	}
	indexLyng := `package pages

import "github.com/lyn-framework/lyn-go/lyn"

func Index() lyn.Node {
	return (<h1>DevServer V1</h1>)
}
`
	if err := os.WriteFile(filepath.Join(dir, "ui", "pages", "index.lyng"), []byte(indexLyng), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "public", "app.css"), []byte("body{color:black}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestDevServerServeHotReloadAndErrors(t *testing.T) {
	// 1. Default Host/Port + nonexistent target returns os.Stat error
	if err := Serve(context.Background(), ServeOptions{Target: filepath.Join(t.TempDir(), "missing")}); err == nil {
		t.Fatal("expected error for missing target")
	}

	// 2. Single-file mode with unreadable file returns stageSingleFileProject error
	unreadable := filepath.Join(t.TempDir(), "secret.lyng")
	_ = os.WriteFile(unreadable, []byte("package pages\n"), 0o000)
	t.Cleanup(func() { _ = os.Chmod(unreadable, 0o644) })
	if err := Serve(context.Background(), ServeOptions{Target: unreadable, Port: 19881}); err == nil {
		t.Fatal("expected error for unreadable single .lyng file")
	}

	// 3. Port already in use -> srv.ListenAndServe returns error
	occupiedLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupiedLn.Close()
	occupiedPort := occupiedLn.Addr().(*net.TCPAddr).Port
	if err := Serve(context.Background(), ServeOptions{Target: t.TempDir(), Host: "127.0.0.1", Port: occupiedPort}); err == nil {
		t.Fatal("expected listen error on occupied port")
	}

	// 4. Full Serve lifecycle with Hot: true — initial build, proxy, HMR, CSS reload, code hot reload, compile error reload, clean shutdown
	dir := makeMinimalBuildableApp(t)
	port, err := pickFreePort()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		errCh <- Serve(ctx, ServeOptions{
			Target: dir,
			Host:   "127.0.0.1",
			Port:   port,
			Hot:    true,
		})
	}()

	baseURL := fmt.Sprintf("http://127.0.0.1:%d", port)
	// Wait until proxied "/" returns V1
	var body string
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get(baseURL + "/")
		if err == nil {
			b, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK && strings.Contains(string(b), "DevServer V1") {
				body = string(b)
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	if body == "" {
		t.Fatal("dev server never served initial proxied response")
	}

	// Check HMR JSON endpoint
	resp, err := http.Get(baseURL + "/_lyn/hmr")
	if err != nil {
		t.Fatalf("HMR GET failed: %v", err)
	}
	hmr1Bytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(hmr1Bytes), `"code":`) {
		t.Fatalf("unexpected HMR response: %d %s", resp.StatusCode, string(hmr1Bytes))
	}

	// Trigger CSS-only watchLoop reload
	if err := os.WriteFile(filepath.Join(dir, "public", "app.css"), []byte("body{color:blue}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cssUpdated := false
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		r, err := http.Get(baseURL + "/_lyn/hmr")
		if err == nil {
			b, _ := io.ReadAll(r.Body)
			_ = r.Body.Close()
			if string(b) != string(hmr1Bytes) {
				cssUpdated = true
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !cssUpdated {
		t.Fatal("expected watchLoop to detect CSS update and broadcast HMR")
	}

	// Trigger valid .lyng code reload (exercises rebuild(true) and killing old child process!)
	v2Lyng := `package pages

import "github.com/lyn-framework/lyn-go/lyn"

func Index() lyn.Node {
	return (<h1>DevServer V2</h1>)
}
`
	if err := os.WriteFile(filepath.Join(dir, "ui", "pages", "index.lyng"), []byte(v2Lyng), 0o644); err != nil {
		t.Fatal(err)
	}
	reloaded := false
	deadline = time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		r, err := http.Get(baseURL + "/")
		if err == nil {
			b, _ := io.ReadAll(r.Body)
			_ = r.Body.Close()
			if r.StatusCode == http.StatusOK && strings.Contains(string(b), "DevServer V2") {
				reloaded = true
				break
			}
		}
		time.Sleep(80 * time.Millisecond)
	}
	if !reloaded {
		t.Fatal("expected watchLoop to hot reload V2")
	}

	// Trigger broken .lyng code reload (exercises rebuild error path in watchLoop + RenderCompileErrors!)
	if err := os.WriteFile(filepath.Join(dir, "ui", "pages", "index.lyng"), []byte("package pages\nfunc Index() lyn.Node { return (<h1) }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sawErrPage := false
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r, err := http.Get(baseURL + "/")
		if err == nil {
			b, _ := io.ReadAll(r.Body)
			_ = r.Body.Close()
			if r.StatusCode == http.StatusInternalServerError && strings.Contains(string(b), "Compile Error") {
				sawErrPage = true
				break
			}
		}
		time.Sleep(80 * time.Millisecond)
	}
	if !sawErrPage {
		t.Fatal("expected dev server to serve Compile Error page after syntax break")
	}

	// Shutdown cleanly
	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("Serve returned unexpected error on shutdown: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not exit on context cancel")
	}
}

func TestDevServerSingleFileStagingAndUnitHelpers(t *testing.T) {
	// stageSingleFileProject with valid .lyng file and empty rootComp (auto-detects first component)
	dir := t.TempDir()
	singleFile := filepath.Join(dir, "counter.lyng")
	src := `package pages

import "github.com/lyn-framework/lyn-go/lyn"

func Counter() lyn.Node {
	return (<div>hello</div>)
}
`
	if err := os.WriteFile(singleFile, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	stageDir, err := stageSingleFileProject(singleFile, "")
	if err != nil {
		t.Fatalf("stageSingleFileProject failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(stageDir, "main.go")); err != nil {
		t.Fatalf("expected staged main.go: %v", err)
	}
	if _, err := os.Stat(filepath.Join(stageDir, "lyn.json")); err != nil {
		t.Fatalf("expected staged lyn.json: %v", err)
	}

	// Serve in single-file mode with immediate cancel after listening (build fails due to no go.mod in staged dir -> shows build error page)
	port, err := pickFreePort()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- Serve(ctx, ServeOptions{Target: singleFile, Host: "127.0.0.1", Port: port, Hot: false})
	}()
	baseURL := fmt.Sprintf("http://127.0.0.1:%d", port)
	sawBuildErr := false
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r, err := http.Get(baseURL + "/")
		if err == nil {
			b, _ := io.ReadAll(r.Body)
			_ = r.Body.Close()
			if r.StatusCode == http.StatusInternalServerError && strings.Contains(string(b), "Go Build Error") {
				sawBuildErr = true
				break
			}
		}
		time.Sleep(40 * time.Millisecond)
	}
	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("single-file Serve shutdown error: %v", err)
	}
	if !sawBuildErr {
		t.Fatal("expected Go Build Error page in staged single-file mode without go.mod")
	}

	// DevServer.ServeHTTP direct branch coverage (503 starting, compileErr, buildErr, HMR)
	ds := &DevServer{
		projectDir: dir,
		hub:        NewHMRHub("h1", "c1"),
	}
	w := httptest.NewRecorder()
	ds.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when proxy is nil, got %d", w.Code)
	}
	ds.buildErr = "compile failed"
	w = httptest.NewRecorder()
	ds.ServeHTTP(w, localDevReq("GET", "/"))
	if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "Go Build Error") {
		t.Fatalf("expected Go Build Error page, got %d", w.Code)
	}
	ds.compileErr = []*compiler.CompileError{{File: "x.lyng", Line: 1, Message: "bad"}}
	w = httptest.NewRecorder()
	ds.ServeHTTP(w, localDevReq("GET", "/"))
	if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "Compile Error") {
		t.Fatalf("expected Compile Error page, got %d", w.Code)
	}

	// rebuild error when CompileProject returns err without res.Errors (blocked .lyn-cache)
	blockedDir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(blockedDir, "ui"), 0o755)
	_ = os.WriteFile(filepath.Join(blockedDir, "ui", "ok.lyng"), []byte("package ui\nimport \"github.com/lyn-framework/lyn-go/lyn\"\nfunc Ok() lyn.Node { return (<p>ok</p>) }\n"), 0o644)
	_ = os.WriteFile(filepath.Join(blockedDir, ".lyn-cache"), []byte("blocker"), 0o644)
	dsBlocked := &DevServer{projectDir: blockedDir, hub: NewHMRHub("a", "b")}
	if err := dsBlocked.rebuild(false); err == nil {
		t.Fatal("expected rebuild error when .lyn-cache is a file")
	}
	if dsBlocked.buildErr == "" {
		t.Fatal("expected dsBlocked.buildErr to be set")
	}

	// waitForTCP: success against real listener and timeout against closed port
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if err := waitForTCP(ln.Addr().String(), time.Second); err != nil {
		t.Fatalf("waitForTCP failed on open listener: %v", err)
	}
	closedAddr := ln.Addr().String()
	_ = ln.Close()
	if err := waitForTCP(closedAddr, 60*time.Millisecond); err == nil {
		t.Fatal("expected waitForTCP timeout on closed port")
	}

	// Verify stopChild on nil proc is safe
	ds.stopChild()
	_ = url.URL{}
}

func makeSplitBuildableApp(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "ui", "pages"), 0o755); err != nil {
		t.Fatal(err)
	}
	goMod := fmt.Sprintf("module splitdevapp\n\ngo 1.24\n\nrequire github.com/lyn-framework/lyn-go v0.1.0\n\nreplace github.com/lyn-framework/lyn-go => %s\n", devRepoRoot(t))
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(goMod), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "lyn.json"), []byte(`{"sources":{"ui":""},"cache":".lyn-cache","navigation":"spa"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	mainGo := `package main

import (
	"github.com/lyn-framework/lyn-go/lyn"
	"github.com/lyn-framework/lyn-go/src/service"
)

func main() {
	app := lyn.FromConfig("lyn.json")
	_ = service.BootFromEnv(app.Server)
	app.MustRun()
}
`
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(mainGo), 0o644); err != nil {
		t.Fatal(err)
	}
	indexLyng := `package pages

import (
	"os"
	"github.com/lyn-framework/lyn-go/lyn"
)

//lyn:service billing
func ChargeCard(amount int) string {
	return "charged:" + os.Getenv("LYN_SERVICE")
}

func Index() lyn.Node {
	msg := lyn.State("")
	svc := os.Getenv("LYN_SERVICE")
	return (
		<div>
			<h1>Node:{svc}</h1>
			<button onClick={() => msg = ChargeCard(10)}>Pay</button>
			<p>{msg}</p>
		</div>
	)
}
`
	if err := os.WriteFile(filepath.Join(dir, "ui", "pages", "index.lyng"), []byte(indexLyng), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestBuildSplitEnvAndSplitDevServer(t *testing.T) {
	// 1. Unit tests for buildSplitEnv
	gwEnv, specs := buildSplitEnv(nil, 2, 9000, "")
	if gwEnv != nil || specs != nil {
		t.Fatalf("expected nil for empty services, got %v %v", gwEnv, specs)
	}

	gwEnv, specs = buildSplitEnv([]string{"billing", "reports"}, 2, 9000, "")
	if len(gwEnv) != 3 || len(specs) != 4 {
		t.Fatalf("unexpected split env sizes: gw=%d specs=%d", len(gwEnv), len(specs))
	}
	if gwEnv[0] != "LYN_SERVICE=gateway" || !strings.HasPrefix(gwEnv[1], "LYN_SPLIT_SERVICES=") || !strings.HasPrefix(gwEnv[2], "INTERNAL_SERVICE_KEY=") {
		t.Fatalf("unexpected gatewayEnv: %v", gwEnv)
	}
	secret := strings.TrimPrefix(gwEnv[2], "INTERNAL_SERVICE_KEY=")
	if len(secret) != 48 {
		t.Fatalf("expected 48-char hex secret, got %q", secret)
	}
	if specs[0].Service != "billing" || specs[0].Addr != "127.0.0.1:9001" {
		t.Fatalf("unexpected first worker spec: %+v", specs[0])
	}

	gwEnv2, specs2 := buildSplitEnv([]string{"billing"}, 1, 9100, "fixed-secret")
	if gwEnv2[2] != "INTERNAL_SERVICE_KEY=fixed-secret" || specs2[0].Env[2] != "INTERNAL_SERVICE_KEY=fixed-secret" {
		t.Fatalf("expected explicit secret to be preserved: %v / %v", gwEnv2, specs2[0].Env)
	}

	// 2. Serve with Service: "billing" passes LYN_SERVICE=billing
	splitDir := makeSplitBuildableApp(t)
	svcPort, err := pickFreePort()
	if err != nil {
		t.Fatal(err)
	}
	ctx1, cancel1 := context.WithCancel(context.Background())
	errCh1 := make(chan error, 1)
	go func() {
		errCh1 <- Serve(ctx1, ServeOptions{
			Target:  splitDir,
			Host:    "127.0.0.1",
			Port:    svcPort,
			Hot:     false,
			Service: "billing",
		})
	}()
	svcURL := fmt.Sprintf("http://127.0.0.1:%d/", svcPort)
	gotSvcNode := false
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get(svcURL)
		if err == nil {
			b, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK && strings.Contains(string(b), "Node:billing") {
				gotSvcNode = true
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	cancel1()
	if err := <-errCh1; err != nil {
		t.Fatalf("isolated service Serve error: %v", err)
	}
	if !gotSvcNode {
		t.Fatal("expected LYN_SERVICE=billing in isolated service child")
	}

	// 3. Serve with Split: true, Replicas: 2 spawns isolated billing replicas and routes gateway RPC
	gwPort, err := pickFreePort()
	if err != nil {
		t.Fatal(err)
	}
	ctx2, cancel2 := context.WithCancel(context.Background())
	errCh2 := make(chan error, 1)
	go func() {
		errCh2 <- Serve(ctx2, ServeOptions{
			Target:   splitDir,
			Host:     "127.0.0.1",
			Port:     gwPort,
			Hot:      false,
			Split:    true,
			Replicas: 2,
		})
	}()
	gwURL := fmt.Sprintf("http://127.0.0.1:%d", gwPort)
	gotGateway := false
	deadline = time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get(gwURL + "/")
		if err == nil {
			b, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK && strings.Contains(string(b), "Node:gateway") {
				gotGateway = true
				break
			}
		}
		time.Sleep(60 * time.Millisecond)
	}
	if !gotGateway {
		cancel2()
		<-errCh2
		t.Fatal("expected gateway node to come up in --split mode")
	}

	// Invoke ChargeCard RPC through the gateway -> forwarded to a billing replica!
	rpcReq, _ := http.NewRequest("POST", gwURL+"/_lyn/rpc", strings.NewReader(`{"fn":"splitdevapp/ui/pages.ChargeCard","args":[10]}`))
	rpcReq.Header.Set("Content-Type", "application/json")
	rpcReq.Header.Set("X-Lyn-Rpc", "1")
	rpcResp, err := http.DefaultClient.Do(rpcReq)
	if err != nil {
		cancel2()
		<-errCh2
		t.Fatalf("RPC request failed: %v", err)
	}
	rpcBody, _ := io.ReadAll(rpcResp.Body)
	_ = rpcResp.Body.Close()
	if rpcResp.StatusCode != http.StatusOK || !strings.Contains(string(rpcBody), "charged:billing") {
		cancel2()
		<-errCh2
		t.Fatalf("expected split RPC forwarded to billing replica, got %d %s", rpcResp.StatusCode, string(rpcBody))
	}

	cancel2()
	if err := <-errCh2; err != nil {
		t.Fatalf("split Serve shutdown error: %v", err)
	}

	// 4. Serve with Split: true when app has NO //lyn:service functions falls back cleanly to single-process mode
	plainDir := makeMinimalBuildableApp(t)
	plainPort, err := pickFreePort()
	if err != nil {
		t.Fatal(err)
	}
	ctx3, cancel3 := context.WithCancel(context.Background())
	errCh3 := make(chan error, 1)
	go func() {
		errCh3 <- Serve(ctx3, ServeOptions{
			Target: plainDir,
			Host:   "127.0.0.1",
			Port:   plainPort,
			Hot:    false,
			Split:  true,
		})
	}()
	plainURL := fmt.Sprintf("http://127.0.0.1:%d/", plainPort)
	gotPlain := false
	deadline = time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get(plainURL)
		if err == nil {
			b, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK && strings.Contains(string(b), "DevServer V1") {
				gotPlain = true
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	cancel3()
	if err := <-errCh3; err != nil {
		t.Fatalf("plain split fallback Serve error: %v", err)
	}
	if !gotPlain {
		t.Fatal("expected single-process fallback in --split mode without services")
	}

	// 5. Process startup error paths: missing binary and listen timeout
	if _, err := startAppProcess(filepath.Join(t.TempDir(), "no-such-bin"), t.TempDir(), "127.0.0.1:1", nil, 50*time.Millisecond); err == nil {
		t.Fatal("expected start error for missing binary")
	}
	if _, err := startSplitWorkers(filepath.Join(t.TempDir(), "no-such-bin"), t.TempDir(), specs[:1], 50*time.Millisecond); err == nil {
		t.Fatal("expected split worker start error")
	}
	// Existing executable that exits immediately without listening on TCP -> waitForTCP timeout
	noopBin := "/usr/bin/true"
	if _, err := os.Stat(noopBin); err != nil {
		noopBin = "/bin/true"
	}
	closedPort, _ := pickFreePort()
	if _, err := startAppProcess(noopBin, t.TempDir(), fmt.Sprintf("127.0.0.1:%d", closedPort), nil, 60*time.Millisecond); err == nil {
		t.Fatal("expected listen timeout error for non-listening process")
	}
}
