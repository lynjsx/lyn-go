package dev

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
)

type noUsers struct{}

func (noUsers) FindByEmail(string) (*auth.User, error) { return nil, errors.New("gone") }
func (noUsers) FindByID(string) (*auth.User, error)    { return nil, errors.New("gone") }
func (noUsers) ListUsers() ([]*auth.User, error)       { return nil, errors.New("gone") }

// An account whose source is gone or doesn't answer is signed out: never the account as it once was.
func TestConsoleAccountsWithoutTheirSource(t *testing.T) {
	a := &Admin{Auth: auth.NewManager(nil)}
	was := adminSession{User: &auth.User{ID: "1", Role: "admin"}, Source: adminFromProvider}
	a.Auth.Provider = nil
	if u := a.currentAdminUser(context.Background(), was); u != nil {
		t.Errorf("without a provider: %v", u)
	}
	a.Auth.Provider = noUsers{}
	if u := a.currentAdminUser(context.Background(), was); u != nil {
		t.Errorf("a provider that fails: %v", u)
	}
	if e := (&Admin{}).enforcer(); e != nil {
		t.Errorf("a console without an app and accounts has no rules: %v", e)
	}
}

func TestWaitForChild(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	running, gone := make(chan struct{}), make(chan struct{})
	close(gone)
	if err := waitForChild(addr, running, 5*time.Second); err != nil {
		t.Errorf("a child that listens: %v", err)
	}
	if err := waitForChild(addr, gone, 5*time.Second); !errors.Is(err, errChildExited) {
		t.Errorf("a child that ended: %v", err)
	}
	_ = l.Close()
	if err := waitForChild(addr, running, 60*time.Millisecond); err == nil || !strings.Contains(err.Error(), "timeout") {
		t.Errorf("nobody listens: %v", err)
	}
	soon := make(chan struct{})
	time.AfterFunc(60*time.Millisecond, func() { close(soon) })
	if err := waitForChild(addr, soon, 5*time.Second); !errors.Is(err, errChildExited) {
		t.Errorf("it ends meanwhile: %v", err)
	}
}

// The message of a port in use is found also where two writes meet, after any amount of other output.
func TestBindFailWatchAcrossWrites(t *testing.T) {
	var w bindFailWatch
	for _, part := range []string{strings.Repeat("log line\n", 40), "listen tcp: bind: address al", "ready in use\n"} {
		if w.seen {
			t.Fatal("too early")
		}
		if n, err := w.Write([]byte(part)); n != len(part) || err != nil {
			t.Fatal(n, err)
		}
	}
	if !w.seen {
		t.Error("the message wasn't found")
	}
}

func TestSmallAnswersOfTheConsoles(t *testing.T) {
	if unixOf(time.Time{}) != 0 || unixOf(time.Time{}, time.Unix(7, 0)) != 7 {
		t.Error("the first time that is set")
	}
	if startsDollarQuote("$") || startsDollarQuote("$tag") || startsDollarQuote("$1$") || !startsDollarQuote("$tag$ x") {
		t.Error("dollar quotes")
	}
	s := &Studio{}
	if s.sessionValue(nil, "x") != "" || s.relPath("") != "" {
		t.Error("a Studio without accounts")
	}
	item := (&Admin{}).buildItem("id", "rpc", "app.sendMail", "Sends it.", "", "POST", "", nil, nil, nil, lyn.AdminMeta{}, "registered")
	if item.Group != "General" || item.Type != lyn.AdminAction || item.Title == "" {
		t.Errorf("%+v", item)
	}
}
