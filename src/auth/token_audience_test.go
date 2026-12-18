package auth

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestTokensForOneTypeAndAudience(t *testing.T) {
	m := NewManager(nil)
	u := &User{ID: "1"}
	plain, _ := m.IssueToken(u, time.Hour)
	download, err := m.IssueTokenFor(u, time.Hour, "download", "reports")
	if err != nil {
		t.Fatal(err)
	}
	if c, err := m.VerifyTokenFor(download, "download", "reports"); err != nil || c.Aud != "reports" || c.Typ != "download" {
		t.Errorf("%+v %v", c, err)
	}
	for _, c := range []struct{ token, typ, aud, want string }{
		{download, "download", "", "another audience"},
		{download, "download", "billing", "another audience"},
		{download, TokenTypeAccess, "reports", "token type"},
		{download, "", "reports", "token type"},
		{plain, TokenTypeAccess, "reports", "another audience"},
	} {
		if _, err := m.VerifyTokenFor(c.token, c.typ, c.aud); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s/%s: got %v, want %q", c.typ, c.aud, err, c.want)
		}
	}
	if _, err := m.VerifyToken(download); err == nil {
		t.Error("a download token signs in")
	}
	if _, err := m.IssueTokenFor(u, time.Hour, "", "x"); err == nil {
		t.Error("a token without a type")
	}

	// Two apps that share a secret don't take each other's tokens
	other := NewManager(nil)
	other.TokenSecret, other.TokenAudience = m.TokenSecret, "admin-api"
	if _, err := other.VerifyToken(plain); err == nil {
		t.Error("a token without an audience was accepted by an app that has one")
	}
	tok, _ := other.IssueToken(u, time.Hour)
	if _, err := other.VerifyToken(tok); err != nil {
		t.Error(err)
	}
	if _, err := m.VerifyToken(tok); err == nil {
		t.Error("a token for admin-api was accepted elsewhere")
	}
}

func TestTokenClockLeeway(t *testing.T) {
	m := NewManager(nil)
	token := func(issued, expires time.Time) string {
		b, _ := json.Marshal(TokenClaims{Typ: TokenTypeAccess, Sub: "1", IssuedAt: issued.UnixMilli(), Exp: expires.Unix()})
		p := base64.RawURLEncoding.EncodeToString(b)
		return p + "." + macToken(m.TokenSecret, tokenMACDomain, p)
	}
	now := time.Now()
	for name, c := range map[string]struct {
		issued, expires time.Time
		ok              bool
	}{
		"fine":                     {now, now.Add(time.Minute), true},
		"expired 20 seconds ago":   {now.Add(-time.Hour), now.Add(-20 * time.Second), true},
		"expired 40 seconds ago":   {now.Add(-time.Hour), now.Add(-40 * time.Second), false},
		"issued 20 seconds ahead":  {now.Add(20 * time.Second), now.Add(time.Hour), true},
		"issued 5 minutes ahead":   {now.Add(5 * time.Minute), now.Add(time.Hour), false},
		"issued and expired today": {now.Add(-time.Hour), now.Add(-time.Minute), false},
	} {
		if _, err := m.VerifyToken(token(c.issued, c.expires)); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}
