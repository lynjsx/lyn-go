package core

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/lyn-framework/lyn-go/lyn"
	"github.com/lyn-framework/lyn-go/src/service"
)

// FraudServiceHost runs an authentic HTTP RPC microservice ("fraud-engine")
// guarded by HMAC-SHA256 service-to-service authentication (src/service).
type FraudServiceHost struct {
	mu       sync.Mutex
	server   *http.Server
	listener net.Listener
	rpcURL   string
	secret   string
}

// StartFraudService boots the loopback fraud-engine RPC server and registers it
// in service.Default with prefix forwarding ("fraud.").
func StartFraudService(secret string, dualLimit func() float64) (*FraudServiceHost, error) {
	if secret == "" {
		secret = "meridian-mesh-hmac-secret-2026"
	}
	reg := lyn.NewServerRegistry()

	reg.Register("fraud.ScoreTransfer", lyn.ServerFuncMeta{
		Call: func(ctx context.Context, pos []json.RawMessage, named map[string]json.RawMessage) (any, error) {
			if err := lyn.CheckExactArgs(pos, named, "amount", "memo", "kycStatus", "dailyUsed"); err != nil {
				return nil, err
			}
			var amount float64
			var memo, kycStatus string
			var dailyUsed float64
			if err := lyn.DecodeArg(pos, named, 0, "amount", &amount); err != nil {
				return nil, err
			}
			if err := lyn.DecodeArg(pos, named, 1, "memo", &memo); err != nil {
				return nil, err
			}
			if err := lyn.DecodeArg(pos, named, 2, "kycStatus", &kycStatus); err != nil {
				return nil, err
			}
			if err := lyn.DecodeArg(pos, named, 3, "dailyUsed", &dailyUsed); err != nil {
				return nil, err
			}
			caller := "unknown"
			if claims, ok := service.ClaimsFromContext(ctx); ok && claims != nil {
				caller = claims.Service
			}
			limit := 5000.0
			if dualLimit != nil {
				limit = dualLimit()
			}
			return evaluateTransferRisk(amount, memo, kycStatus, dailyUsed, limit, caller), nil
		},
	})

	reg.Register("fraud.CheckSanctions", lyn.ServerFuncMeta{
		Call: func(ctx context.Context, pos []json.RawMessage, named map[string]json.RawMessage) (any, error) {
			if err := lyn.CheckExactArgs(pos, named, "subject"); err != nil {
				return nil, err
			}
			var subject string
			if err := lyn.DecodeArg(pos, named, 0, "subject", &subject); err != nil {
				return nil, err
			}
			low := strings.ToLower(subject)
			hit := strings.Contains(low, "offshore") || strings.Contains(low, "shell") || strings.Contains(low, "sanction")
			note := "Clear — no sanctions hit"
			if hit {
				note = "Potential sanctions / shell-entity keyword match"
			}
			return SanctionsResult{Match: hit, Subject: subject, Note: note}, nil
		},
	})

	mux := http.NewServeMux()
	rpcHandler := service.Middleware(secret, "meridian-bank")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(lyn.WithHTTP(r.Context(), w, r))
		reg.HandleHTTP(w, r)
	}))
	mux.Handle("/_lyn/rpc", rpcHandler)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("fraud service listen: %w", err)
	}
	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		_ = srv.Serve(ln)
	}()

	rpcURL := fmt.Sprintf("http://%s/_lyn/rpc", ln.Addr().String())
	service.Identify("meridian-bank")
	if err := service.Register(service.Config{
		Name:     "fraud-engine",
		URL:      rpcURL,
		Secret:   secret,
		Prefixes: []string{"fraud."},
		Timeout:  5 * time.Second,
		Retries:  2,
	}); err != nil {
		_ = srv.Close()
		return nil, err
	}

	return &FraudServiceHost{
		server:   srv,
		listener: ln,
		rpcURL:   rpcURL,
		secret:   secret,
	}, nil
}

// URL returns the fraud-engine RPC endpoint URL.
func (f *FraudServiceHost) URL() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.rpcURL
}

// Close shuts down the fraud microservice cleanly.
func (f *FraudServiceHost) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.server == nil {
		return nil
	}
	err := f.server.Close()
	f.server = nil
	return err
}

func evaluateTransferRisk(amount float64, memo, kycStatus string, dailyUsed, dualLimit float64, caller string) RiskScore {
	score := 8
	reasons := []string{}
	if amount >= dualLimit {
		score += 40
		reasons = append(reasons, fmt.Sprintf("Amount $%.2f meets/exceeds dual-control limit $%.2f", amount, dualLimit))
	} else if amount >= dualLimit*0.6 {
		score += 18
		reasons = append(reasons, "Elevated transfer value (>60% of dual-control threshold)")
	}
	if dailyUsed+amount > 15000 {
		score += 22
		reasons = append(reasons, "High 24h cumulative transfer velocity")
	}
	if kycStatus != "verified" {
		score += 25
		reasons = append(reasons, "Sender KYC status is "+kycStatus)
	}
	lowMemo := strings.ToLower(memo)
	for _, kw := range []string{"crypto", "offshore", "urgent", "bearer", "cashout"} {
		if strings.Contains(lowMemo, kw) {
			score += 28
			reasons = append(reasons, "High-risk keyword in memo: "+kw)
			break
		}
	}
	if score > 99 {
		score = 99
	}
	level := "low"
	if score >= 65 {
		level = "high"
	} else if score >= 35 {
		level = "medium"
	}
	if len(reasons) == 0 {
		reasons = append(reasons, "Standard domestic transfer within normal velocity")
	}
	return RiskScore{
		Score:        score,
		Level:        level,
		Reasons:      reasons,
		RequiresDual: amount >= dualLimit || score >= 60,
		EvaluatedBy:  "fraud-engine (signed by " + caller + ")",
	}
}
