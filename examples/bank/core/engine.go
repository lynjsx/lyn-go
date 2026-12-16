package core

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lyn-framework/lyn-go/lyn"
	"github.com/lyn-framework/lyn-go/src/auth"
	"github.com/lyn-framework/lyn-go/src/broadcast"
	"github.com/lyn-framework/lyn-go/src/cache"
	"github.com/lyn-framework/lyn-go/src/config"
	"github.com/lyn-framework/lyn-go/src/db"
	"github.com/lyn-framework/lyn-go/src/events"
	"github.com/lyn-framework/lyn-go/src/mail"
	"github.com/lyn-framework/lyn-go/src/notify"
	"github.com/lyn-framework/lyn-go/src/queue"
	"github.com/lyn-framework/lyn-go/src/schedule"
	"github.com/lyn-framework/lyn-go/src/service"
	"github.com/lyn-framework/lyn-go/src/storage"
	"github.com/lyn-framework/lyn-go/src/trace"
	"github.com/lyn-framework/lyn-go/src/ui"
	"github.com/lyn-framework/lyn-go/src/workflow"
)

// EmailTemplateRenderer renders a .lyng lyn.Node email body for transaction receipts.
type EmailTemplateRenderer func(toName, headline, ref, detail string, amount float64) lyn.Node

// BankEngine owns Meridian Core Bank's transactional ledger, users, workflows,
// jobs, scheduled tasks, SQL connection, storage disk, cache, and fraud microservice.
type BankEngine struct {
	mu                sync.RWMutex
	dataDir           string
	dsn               string
	users             []BankUser
	accounts          []Account
	ledger            []LedgerEntry
	wires             []WireTransfer
	loans             []LoanApplication
	kycDocs           []KYCDocument
	exports           []StatementExport
	alerts            []FraudAlert
	audit             []AuditEntry
	notifications     []NotificationItem
	seq               int
	interestRunsCount int

	dbConn        *db.Connection
	migrator      *db.Migrator
	cacheStore    *cache.MemoryStore
	disk          storage.Disk
	fraud         *FraudServiceHost
	workerCancel  context.CancelFunc
	schedCancel   context.CancelFunc
	bgDone        []chan struct{} // closed when the queue worker / scheduler loops have returned
	emailRenderer EmailTemplateRenderer
	bootstrapped  bool
}

var (
	defaultMu           sync.RWMutex
	defaultEngine       *BankEngine
	globalEmailRenderer EmailTemplateRenderer
)

// Default returns the active BankEngine singleton, bootstrapping lazily if needed.
func Default() *BankEngine {
	defaultMu.RLock()
	e := defaultEngine
	defaultMu.RUnlock()
	if e != nil {
		return e
	}
	eng, err := Bootstrap("")
	if err != nil {
		panic("bank/core: failed lazy bootstrap: " + err.Error())
	}
	return eng
}

// SetEmailRenderer registers a .lyng component renderer used by SendReceiptEmailJob.
func SetEmailRenderer(fn EmailTemplateRenderer) {
	defaultMu.Lock()
	globalEmailRenderer = fn
	e := defaultEngine
	defaultMu.Unlock()
	if e != nil {
		e.mu.Lock()
		e.emailRenderer = fn
		e.mu.Unlock()
	}
}

// Shutdown stops background workers, scheduler, and the fraud microservice cleanly.
func Shutdown() {
	defaultMu.Lock()
	e := defaultEngine
	defaultEngine = nil
	defaultMu.Unlock()
	if e != nil {
		e.Close()
	}
}

// Close releases engine background goroutines and loopback servers.
func (e *BankEngine) Close() {
	e.mu.Lock()
	wc := e.workerCancel
	sc := e.schedCancel
	fr := e.fraud
	done := e.bgDone
	e.workerCancel = nil
	e.schedCancel = nil
	e.fraud = nil
	e.bgDone = nil
	e.mu.Unlock()

	if wc != nil {
		wc()
	}
	if sc != nil {
		sc()
	}
	// Wait for the worker and scheduler loops (and their in-flight jobs) to return, so a
	// following Bootstrap never swaps package defaults (notify.Default, ...) under a running job.
	deadline := time.After(10 * time.Second)
	for _, ch := range done {
		select {
		case <-ch:
		case <-deadline:
		}
	}
	if fr != nil {
		_ = fr.Close()
	}
}

// Bootstrap initializes all Meridian Core Bank subsystems and registers hooks across
// config, db, cache, storage, auth, events, queue, workflow, schedule, mail, notify,
// broadcast, trace, service, and ui.
func Bootstrap(dataDir string) (*BankEngine, error) {
	defaultMu.Lock()
	if defaultEngine != nil {
		defaultEngine.Close()
		defaultEngine = nil
	}
	defaultMu.Unlock()

	if dataDir == "" {
		dataDir = config.Env("BANK_DATA_DIR", filepath.Join(".lyn-cache", "bank-data"))
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, fmt.Errorf("create bank data dir: %w", err)
	}

	// 1. Config defaults
	config.Set("bank.name", config.Env("APP_NAME", "Meridian Core Bank"))
	config.Set("bank.wire_limit", parseFloatEnv("BANK_WIRE_DUAL_CONTROL_LIMIT", 5000))
	config.Set("bank.savings_apr", parseFloatEnv("BANK_SAVINGS_APR", 4.25))
	config.Set("bank.daily_limit", parseFloatEnv("BANK_DAILY_TRANSFER_LIMIT", 25000))

	// 2. Semantic Z-Index layers (src/ui)
	ui.ZIndexReset()
	_ = ui.ZIndexConfigure(map[string]int{
		"sticky":  100,
		"overlay": 300,
		"drawer":  420,
		"modal":   520,
		"toast":   720,
		"tooltip": 820,
	})

	// 3. Embedded zero-dependency SQL connection + Migrations (src/db)
	registerMemSQLDriver()
	dsn := fmt.Sprintf("meridian-%d", time.Now().UnixNano())
	resetMemStore(dsn)
	conn, err := db.Connect("meridian_mem", dsn)
	if err != nil {
		return nil, fmt.Errorf("connect db: %w", err)
	}

	mig := db.NewMigrator(conn, "",
		db.Migration{
			Name: "001_create_ledger_entries",
			Up: func(ctx context.Context, c *db.Connection) error {
				return c.CreateTable(ctx, "ledger_entries", func(t *db.TableBlueprint) {
					t.ID()
					t.String("entry_id")
					t.String("account_no")
					t.String("owner_id")
					t.String("kind")
					t.Float("amount")
					t.String("reference")
					t.String("memo")
					t.Timestamp("created_at")
				})
			},
			Down: func(ctx context.Context, c *db.Connection) error {
				return c.DropTableIfExists(ctx, "ledger_entries")
			},
		},
		db.Migration{
			Name: "002_create_audit_logs",
			Up: func(ctx context.Context, c *db.Connection) error {
				return c.CreateTable(ctx, "audit_logs", func(t *db.TableBlueprint) {
					t.ID()
					t.String("actor_id")
					t.String("actor_role")
					t.String("action")
					t.String("target")
					t.Text("detail")
					t.Timestamp("created_at")
				})
			},
			Down: func(ctx context.Context, c *db.Connection) error {
				return c.DropTableIfExists(ctx, "audit_logs")
			},
		},
	)
	if _, err := mig.Migrate(context.Background()); err != nil {
		return nil, fmt.Errorf("run bank migrations: %w", err)
	}

	// 4. Tagged Cache (src/cache)
	memCache := cache.NewMemoryStore()
	cache.Use(memCache)

	// 5. Local Storage Disk + Signed URLs (src/storage)
	storageRoot := filepath.Join(dataDir, "files")
	localDisk := storage.NewLocalDisk(storageRoot, "/files")
	storage.RegisterDisk("default", localDisk)
	storage.SetSigningKey([]byte(config.Env("BANK_SIGNING_KEY", "meridian-storage-signing-2026")))

	// 6. Mailer (src/mail) — MemoryMailer captures HTML + text into SentHistory for inspection
	mail.Use(mail.NewMemoryMailer())

	// 7. Notify Dispatcher wired with SQL DB + Broadcast Hub (src/notify)
	notify.Default = &notify.Dispatcher{
		DB:         conn,
		HTTPClient: trace.HTTPClient(&http.Client{Timeout: 5 * time.Second}),
		Hub:        broadcast.Default,
	}

	// 8. Tracing + automatic instrumentation of DB, Cache, Queue, Workflow (src/trace)
	trace.Configure("meridian-bank", nil)
	trace.ClearRecent()
	trace.InstrumentAll()

	// 9. Fresh workflow engine + queue manager + event bus + scheduler
	workflow.Default = workflow.NewEngine(workflow.NewMemoryJournal())
	queue.Default = queue.NewManager(queue.NewMemoryDriver())
	events.Default = events.NewBus()
	schedule.Default = schedule.New()
	trace.InstrumentAll() // re-attach trace hooks to fresh queue/workflow instances

	defaultMu.RLock()
	initRenderer := globalEmailRenderer
	defaultMu.RUnlock()

	e := &BankEngine{
		dataDir:       dataDir,
		dsn:           dsn,
		dbConn:        conn,
		migrator:      mig,
		cacheStore:    memCache,
		disk:          localDisk,
		emailRenderer: initRenderer,
	}

	// Seed users with real PBKDF2-SHA256 hashes (src/auth)
	if err := e.seedUsers(); err != nil {
		return nil, err
	}
	e.loadOrSeedState()
	e.syncSeedToSQL(context.Background())

	// 10. Auth provider, token secret, gates, and named route middlewares (src/auth)
	auth.Default = auth.NewManager(e)
	auth.Default.TokenSecret = []byte(config.Env("APP_KEY", "meridian-bank-token-secret-2026"))
	auth.Default.DefineGate("customer", func(u *auth.User) bool {
		return u != nil && (u.Role == RoleCustomer || u.Role == RoleClerk || u.Role == RoleManager)
	})
	auth.Default.DefineGate("clerk", func(u *auth.User) bool {
		return u != nil && (u.Role == RoleClerk || u.Role == RoleManager)
	})
	auth.Default.DefineGate("manager", func(u *auth.User) bool {
		return u != nil && u.Role == RoleManager
	})
	auth.RegisterMiddleware("AuditTrail", func(_ http.ResponseWriter, r *http.Request) error {
		actor := "anonymous"
		role := "guest"
		if u := auth.Default.User(r); u != nil {
			actor = u.ID
			role = u.Role
		}
		e.recordAudit(r.Context(), actor, role, "http.middleware", r.Method+" "+r.URL.Path, "Audited via //lyn:middleware AuditTrail")
		return nil
	})

	// 11. Broadcast channel authorization (src/broadcast)
	broadcast.Default.Auth = func(r *http.Request, channel string) bool {
		u := auth.Default.User(r)
		if u == nil {
			return false
		}
		if channel == "private-managers" {
			return u.Role == RoleManager
		}
		if channel == "private-clerks" {
			return u.Role == RoleClerk || u.Role == RoleManager
		}
		if strings.HasPrefix(channel, "private-user.") {
			targetID := strings.TrimPrefix(channel, "private-user.")
			return u.ID == targetID || u.Role == RoleManager
		}
		return true
	}

	// 12. Start HMAC-authenticated Fraud Scoring Microservice (src/service)
	meshSecret := config.Env("INTERNAL_SERVICE_KEY", "meridian-mesh-hmac-secret-2026")
	fraudHost, err := StartFraudService(meshSecret, func() float64 {
		return e.WireDualLimit()
	})
	if err != nil {
		return nil, err
	}
	e.fraud = fraudHost

	// 13. Register domain event listeners, background jobs, durable workflows, and cron schedules
	e.registerEvents()
	e.registerJobs()
	e.registerWorkflows()
	e.registerSchedules()

	// Start background queue worker and cron scheduler loops
	wCtx, wCancel := context.WithCancel(context.Background())
	e.workerCancel = wCancel
	worker := &queue.Worker{
		Manager:      queue.Default,
		Queues:       []string{"default", "emails", "statements", "compliance"},
		Concurrency:  2,
		PollInterval: 35 * time.Millisecond,
	}
	wDone := make(chan struct{})
	go func() { defer close(wDone); worker.Start(wCtx) }()

	sCtx, sCancel := context.WithCancel(context.Background())
	e.schedCancel = sCancel
	sDone := make(chan struct{})
	go func() { defer close(sDone); schedule.Default.Start(sCtx) }()
	e.bgDone = []chan struct{}{wDone, sDone}

	e.bootstrapped = true
	defaultMu.Lock()
	defaultEngine = e
	defaultMu.Unlock()
	return e, nil
}

// Migrator returns the engine's SQL migrator (also useful for Lyn Studio).
func (e *BankEngine) Migrator() *db.Migrator { return e.migrator }

// DB returns the engine's SQL connection.
func (e *BankEngine) DB() *db.Connection { return e.dbConn }

// FraudServiceURL returns the active fraud-engine microservice RPC URL.
func (e *BankEngine) FraudServiceURL() string {
	if e.fraud == nil {
		return ""
	}
	return e.fraud.URL()
}

// WireDualLimit returns the active dual-control wire threshold from src/config.
func (e *BankEngine) WireDualLimit() float64 {
	if v, ok := config.Get("bank.wire_limit").(float64); ok && v > 0 {
		return v
	}
	return 5000
}

// SavingsAPR returns the active savings APR from src/config.
func (e *BankEngine) SavingsAPR() float64 {
	if v, ok := config.Get("bank.savings_apr").(float64); ok && v > 0 {
		return v
	}
	return 4.25
}

// DailyLimit returns the customer 24h transfer velocity cap from src/config.
func (e *BankEngine) DailyLimit() float64 {
	if v, ok := config.Get("bank.daily_limit").(float64); ok && v > 0 {
		return v
	}
	return 25000
}

func parseFloatEnv(key string, def float64) float64 {
	raw := config.Env(key, "")
	if raw == "" {
		return def
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || v <= 0 {
		return def
	}
	return v
}

// --- auth.UserProvider implementation ---

func (e *BankEngine) FindByEmail(email string) (*auth.User, error) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	low := strings.ToLower(strings.TrimSpace(email))
	for _, u := range e.users {
		if strings.ToLower(u.Email) == low {
			return toAuthUser(u), nil
		}
	}
	return nil, errors.New("user not found")
}

func (e *BankEngine) FindByID(id string) (*auth.User, error) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	for _, u := range e.users {
		if u.ID == id {
			return toAuthUser(u), nil
		}
	}
	return nil, errors.New("user not found")
}

func (e *BankEngine) ListUsers() ([]*auth.User, error) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	out := make([]*auth.User, 0, len(e.users))
	for _, u := range e.users {
		out = append(out, toAuthUser(u))
	}
	return out, nil
}

func toAuthUser(u BankUser) *auth.User {
	ab := make([]string, len(u.Abilities))
	copy(ab, u.Abilities)
	return &auth.User{
		ID:           u.ID,
		Email:        u.Email,
		Name:         u.Name,
		Role:         u.Role,
		PasswordHash: u.PasswordHash,
		Abilities:    ab,
		Extra: map[string]any{
			"branch":    u.Branch,
			"title":     u.Title,
			"kycStatus": u.KYCStatus,
		},
	}
}

// --- Seed & Persistence ---

func (e *BankEngine) seedUsers() error {
	// All demo accounts share demo password "bank1234" hashed with real PBKDF2-SHA256.
	hash, err := auth.HashPassword("bank1234")
	if err != nil {
		return err
	}
	e.users = []BankUser{
		{
			ID: "u-alice", Email: "alice@meridian.bank", Name: "Alice Santos",
			Role: RoleCustomer, Branch: "Makati Flagship", Title: "Premier Customer",
			KYCStatus: "verified", Abilities: []string{"customer", "wire.initiate"},
			PasswordHash: hash,
		},
		{
			ID: "u-bob", Email: "bob@meridian.bank", Name: "Bob Cruz",
			Role: RoleCustomer, Branch: "Makati Flagship", Title: "Retail Customer",
			KYCStatus: "pending", Abilities: []string{"customer", "wire.initiate"},
			PasswordHash: hash,
		},
		{
			ID: "u-claire", Email: "claire@meridian.bank", Name: "Claire Lim",
			Role: RoleCustomer, Branch: "BGC Corporate", Title: "Corporate Client",
			KYCStatus: "verified", Abilities: []string{"customer", "wire.initiate"},
			PasswordHash: hash,
		},
		{
			ID: "u-marco", Email: "marco@meridian.bank", Name: "Marco Reyes",
			Role: RoleClerk, Branch: "Makati Flagship", Title: "Senior Teller & Loan Officer",
			KYCStatus: "verified", Abilities: []string{"customer", "clerk", "teller.cash", "kyc.review", "loan.review"},
			PasswordHash: hash,
		},
		{
			ID: "u-nina", Email: "nina@meridian.bank", Name: "Nina Tan",
			Role: RoleClerk, Branch: "BGC Corporate", Title: "Operations Clerk",
			KYCStatus: "verified", Abilities: []string{"customer", "clerk", "teller.cash", "kyc.review", "loan.review"},
			PasswordHash: hash,
		},
		{
			ID: "u-elena", Email: "elena@meridian.bank", Name: "Elena Navarro",
			Role: RoleManager, Branch: "Makati Flagship", Title: "Branch Manager & Compliance Officer",
			KYCStatus: "verified", Abilities: []string{"*"},
			PasswordHash: hash,
		},
	}
	return nil
}

func (e *BankEngine) statePath() string {
	return filepath.Join(e.dataDir, "bank_state.json")
}

func (e *BankEngine) loadOrSeedState() {
	if raw, err := os.ReadFile(e.statePath()); err == nil {
		var st persistedState
		if json.Unmarshal(raw, &st) == nil && len(st.Accounts) > 0 {
			e.accounts = st.Accounts
			e.ledger = st.Ledger
			e.wires = st.Wires
			e.loans = st.Loans
			e.kycDocs = st.KYCDocs
			e.exports = st.Exports
			e.alerts = st.Alerts
			e.audit = st.Audit
			e.notifications = st.Notifications
			e.seq = st.Seq
			e.interestRunsCount = st.InterestRunsCount
			for i := range e.users {
				if ks, ok := st.KYCByUser[e.users[i].ID]; ok {
					e.users[i].KYCStatus = ks
				}
			}
			return
		}
	}

	now := time.Now().UTC().Format(time.RFC3339)
	e.seq = 100
	e.accounts = []Account{
		{ID: "acc-1001", Number: "MCB-1001-CHK", OwnerID: "u-alice", OwnerName: "Alice Santos", Type: "checking", Currency: "USD", Balance: 18500, Status: "active", InterestAPR: 0.5, CreatedAt: now},
		{ID: "acc-1002", Number: "MCB-1002-SAV", OwnerID: "u-alice", OwnerName: "Alice Santos", Type: "savings", Currency: "USD", Balance: 42000, Status: "active", InterestAPR: 4.25, CreatedAt: now},
		{ID: "acc-2001", Number: "MCB-2001-CHK", OwnerID: "u-bob", OwnerName: "Bob Cruz", Type: "checking", Currency: "USD", Balance: 6400, Status: "active", InterestAPR: 0.5, CreatedAt: now},
		{ID: "acc-2002", Number: "MCB-2002-SAV", OwnerID: "u-bob", OwnerName: "Bob Cruz", Type: "savings", Currency: "USD", Balance: 12250, Status: "active", InterestAPR: 4.25, CreatedAt: now},
		{ID: "acc-3001", Number: "MCB-3001-CHK", OwnerID: "u-claire", OwnerName: "Claire Lim", Type: "checking", Currency: "USD", Balance: 84000, Status: "active", InterestAPR: 0.75, CreatedAt: now},
		{ID: "acc-3002", Number: "MCB-3002-SAV", OwnerID: "u-claire", OwnerName: "Claire Lim", Type: "savings", Currency: "USD", Balance: 125000, Status: "active", InterestAPR: 4.5, CreatedAt: now},
	}
	e.ledger = []LedgerEntry{
		{ID: "led-1", AccountID: "acc-1001", AccountNo: "MCB-1001-CHK", OwnerID: "u-alice", Type: "deposit", Amount: 18500, BalanceAfter: 18500, Reference: "OPEN-1001", Counterparty: "Branch Vault", Memo: "Opening premier deposit", ActorID: "u-marco", ActorRole: RoleClerk, RiskScore: 4, CreatedAt: now},
		{ID: "led-2", AccountID: "acc-1002", AccountNo: "MCB-1002-SAV", OwnerID: "u-alice", Type: "deposit", Amount: 42000, BalanceAfter: 42000, Reference: "OPEN-1002", Counterparty: "Branch Vault", Memo: "High-yield savings funding", ActorID: "u-marco", ActorRole: RoleClerk, RiskScore: 4, CreatedAt: now},
		{ID: "led-3", AccountID: "acc-2001", AccountNo: "MCB-2001-CHK", OwnerID: "u-bob", Type: "deposit", Amount: 6400, BalanceAfter: 6400, Reference: "OPEN-2001", Counterparty: "Branch Vault", Memo: "Initial checking deposit", ActorID: "u-nina", ActorRole: RoleClerk, RiskScore: 6, CreatedAt: now},
		{ID: "led-4", AccountID: "acc-3001", AccountNo: "MCB-3001-CHK", OwnerID: "u-claire", Type: "deposit", Amount: 84000, BalanceAfter: 84000, Reference: "OPEN-3001", Counterparty: "Corporate Treasury", Memo: "Operating treasury liquidity", ActorID: "u-elena", ActorRole: RoleManager, RiskScore: 8, CreatedAt: now},
	}

	// Store a seeded pending KYC document for Bob Cruz on src/storage with a valid SignedURL
	seedKYCKey := "kyc/u-bob-national-id.txt"
	_ = e.disk.Put(context.Background(), seedKYCKey, []byte("MERIDIAN KYC PACKET\nName: Bob Cruz\nDocument: National ID #PH-8824109\nAddress: 42 Ayala Ave, Makati\n"))
	e.kycDocs = []KYCDocument{
		{
			ID:          "kyc-1",
			UserID:      "u-bob",
			UserName:    "Bob Cruz",
			DocType:     "national_id",
			DocNumber:   "PH-8824109",
			StorageKey:  seedKYCKey,
			SignedURL:   storage.SignedURL("/files", seedKYCKey, 24*time.Hour),
			Status:      "pending",
			SubmittedAt: now,
		},
	}
	e.alerts = []FraudAlert{
		{
			ID: "aml-1", ReferenceID: "SEED-VEL-01", AccountID: "acc-3001", AccountNo: "MCB-3001-CHK",
			Amount: 19500, RiskScore: 62, Severity: "medium",
			Reason:     "Pre-seeded compliance watch item for corporate outgoing wire pattern",
			ReportedBy: "u-nina", Status: "open", CreatedAt: now, UpdatedAt: now,
		},
	}
	e.audit = []AuditEntry{
		{ID: "aud-1", ActorID: "u-elena", ActorRole: RoleManager, Action: "bank.bootstrap", Target: "branch", Detail: "Meridian Core Bank initialized with 6 accounts and dual-control policies", CreatedAt: now},
	}
	e.saveLocked()
}

func (e *BankEngine) saveLocked() {
	kycMap := make(map[string]string, len(e.users))
	for _, u := range e.users {
		kycMap[u.ID] = u.KYCStatus
	}
	st := persistedState{
		Accounts:          e.accounts,
		Ledger:            e.ledger,
		Wires:             e.wires,
		Loans:             e.loans,
		KYCDocs:           e.kycDocs,
		Exports:           e.exports,
		Alerts:            e.alerts,
		Audit:             e.audit,
		Notifications:     e.notifications,
		KYCByUser:         kycMap,
		Seq:               e.seq,
		InterestRunsCount: e.interestRunsCount,
		UpdatedAt:         time.Now().UTC(),
	}
	if b, err := json.MarshalIndent(st, "", "  "); err == nil {
		_ = os.WriteFile(e.statePath(), b, 0o644)
	}
}

func (e *BankEngine) nextIDLocked(prefix string) string {
	e.seq++
	return fmt.Sprintf("%s-%d", prefix, e.seq)
}

func (e *BankEngine) syncSeedToSQL(ctx context.Context) {
	e.mu.RLock()
	ledger := append([]LedgerEntry(nil), e.ledger...)
	audit := append([]AuditEntry(nil), e.audit...)
	e.mu.RUnlock()

	for _, le := range ledger {
		_, _ = e.dbConn.Table("ledger_entries").Insert(ctx, map[string]any{
			"entry_id":   le.ID,
			"account_no": le.AccountNo,
			"owner_id":   le.OwnerID,
			"kind":       le.Type,
			"amount":     le.Amount,
			"reference":  le.Reference,
			"memo":       le.Memo,
			"created_at": le.CreatedAt,
		})
	}
	for _, au := range audit {
		_, _ = e.dbConn.Table("audit_logs").Insert(ctx, map[string]any{
			"actor_id":   au.ActorID,
			"actor_role": au.ActorRole,
			"action":     au.Action,
			"target":     au.Target,
			"detail":     au.Detail,
			"created_at": au.CreatedAt,
		})
	}
}

func (e *BankEngine) invalidateBranchCache(ctx context.Context) {
	if e.cacheStore != nil {
		e.cacheStore.FlushTag("branch")
	}
	_ = cache.Forget(ctx, "branch:summary")
}

func (e *BankEngine) recordAudit(ctx context.Context, actorID, actorRole, action, target, detail string) {
	now := time.Now().UTC().Format(time.RFC3339)
	e.mu.Lock()
	entry := AuditEntry{
		ID:        e.nextIDLocked("aud"),
		ActorID:   actorID,
		ActorRole: actorRole,
		Action:    action,
		Target:    target,
		Detail:    detail,
		CreatedAt: now,
	}
	e.audit = append([]AuditEntry{entry}, e.audit...)
	if len(e.audit) > 250 {
		e.audit = e.audit[:250]
	}
	e.saveLocked()
	e.mu.Unlock()

	if e.dbConn != nil {
		_, _ = e.dbConn.Table("audit_logs").Insert(ctx, map[string]any{
			"actor_id":   actorID,
			"actor_role": actorRole,
			"action":     action,
			"target":     target,
			"detail":     detail,
			"created_at": now,
		})
	}
}

func (e *BankEngine) appendSQL(ctx context.Context, le LedgerEntry) {
	if e.dbConn == nil {
		return
	}
	_, _ = e.dbConn.Table("ledger_entries").Insert(ctx, map[string]any{
		"entry_id":   le.ID,
		"account_no": le.AccountNo,
		"owner_id":   le.OwnerID,
		"kind":       le.Type,
		"amount":     le.Amount,
		"reference":  le.Reference,
		"memo":       le.Memo,
		"created_at": le.CreatedAt,
	})
}

func (e *BankEngine) pushNotification(ctx context.Context, userID, email, webhookURL, notifType, title, body string, data map[string]any) {
	now := time.Now().UTC().Format(time.RFC3339)
	e.mu.Lock()
	item := NotificationItem{
		ID:        e.nextIDLocked("ntf"),
		UserID:    userID,
		Type:      notifType,
		Title:     title,
		Body:      body,
		CreatedAt: now,
	}
	e.notifications = append([]NotificationItem{item}, e.notifications...)
	if len(e.notifications) > 200 {
		e.notifications = e.notifications[:200]
	}
	e.saveLocked()
	e.mu.Unlock()

	channels := []string{"database", "broadcast"}
	if email != "" {
		channels = append(channels, "mail")
	}
	if webhookURL != "" {
		channels = append(channels, "webhook")
	}
	_ = notify.Send(ctx, notify.Recipient{
		UserID:     userID,
		Email:      email,
		WebhookURL: webhookURL,
	}, notify.Notification{
		Type:     notifType,
		Title:    title,
		Body:     body,
		Data:     data,
		Channels: channels,
	})
}

// --- Domain Events (src/events) ---

func (e *BankEngine) registerEvents() {
	events.Listen(func(ctx context.Context, ev TransferCompletedEvent) error {
		e.invalidateBranchCache(ctx)
		broadcast.Publish("bank-feed", "transfer.completed", map[string]any{
			"reference": ev.Entry.Reference,
			"accountNo": ev.Entry.AccountNo,
			"amount":    ev.Entry.Amount,
			"type":      ev.Entry.Type,
		})
		e.pushNotification(ctx, ev.UserID, "", "", "transfer.completed",
			fmt.Sprintf("Transaction %s ($%.2f)", ev.Entry.Reference, math.Abs(ev.Entry.Amount)),
			ev.Entry.Memo,
			map[string]any{"accountNo": ev.Entry.AccountNo, "amount": ev.Entry.Amount},
		)
		if ev.UserEmail != "" {
			_, _ = queue.Dispatch(ctx, SendReceiptEmailJob{
				ToEmail:  ev.UserEmail,
				ToName:   ev.UserName,
				Subject:  fmt.Sprintf("[Meridian Bank] Receipt %s ($%.2f)", ev.Entry.Reference, math.Abs(ev.Entry.Amount)),
				Headline: "Transaction Confirmation",
				Amount:   math.Abs(ev.Entry.Amount),
				Ref:      ev.Entry.Reference,
				Detail:   fmt.Sprintf("%s — Account %s (New Balance: $%.2f)", ev.Entry.Memo, ev.Entry.AccountNo, ev.Entry.BalanceAfter),
			}, queue.OnQueue("emails"), queue.WithMaxTries(3))
		}
		if math.Abs(ev.Entry.Amount) >= 3000 {
			_, _ = queue.Dispatch(ctx, ComplianceScreenJob{
				ReferenceID: ev.Entry.Reference,
				AccountID:   ev.Entry.AccountID,
				Amount:      math.Abs(ev.Entry.Amount),
			}, queue.OnQueue("compliance"), queue.WithMaxTries(2))
		}
		return nil
	})

	events.Listen(func(ctx context.Context, ev WireEscalatedEvent) error {
		e.invalidateBranchCache(ctx)
		broadcast.Publish("private-clerks", "wire.awaiting_clerk", ev.Wire)
		broadcast.Publish("private-managers", "wire.escalated", ev.Wire)
		broadcast.Publish("bank-feed", "wire.escalated", map[string]any{
			"wireId": ev.Wire.ID, "amount": ev.Wire.Amount, "status": ev.Wire.Status,
		})
		return nil
	})

	events.Listen(func(ctx context.Context, ev WireSettledEvent) error {
		e.invalidateBranchCache(ctx)
		status := "settled"
		if !ev.Approved {
			status = "rejected"
		}
		broadcast.Publish("bank-feed", "wire."+status, map[string]any{
			"wireId": ev.Wire.ID, "amount": ev.Wire.Amount, "status": status,
		})
		if u, ok := e.userByID(ev.Wire.InitiatorID); ok {
			e.pushNotification(ctx, u.ID, u.Email, u.WebhookURL, "wire."+status,
				fmt.Sprintf("Wire %s %s ($%.2f)", ev.Wire.ID, strings.ToUpper(status), ev.Wire.Amount),
				fmt.Sprintf("Wire to %s was %s. Manager note: %s", ev.Wire.ToAccountNo, status, ev.Wire.ManagerNote),
				map[string]any{"wireId": ev.Wire.ID, "status": status},
			)
		}
		return nil
	})

	events.Listen(func(ctx context.Context, ev LoanDisbursedEvent) error {
		e.invalidateBranchCache(ctx)
		status := "disbursed"
		if !ev.Approved {
			status = "declined"
		}
		broadcast.Publish("bank-feed", "loan."+status, map[string]any{
			"loanId": ev.Loan.ID, "principal": ev.Loan.Principal, "status": status,
		})
		if u, ok := e.userByID(ev.Loan.ApplicantID); ok {
			e.pushNotification(ctx, u.ID, u.Email, u.WebhookURL, "loan."+status,
				fmt.Sprintf("Loan %s %s ($%.2f)", ev.Loan.ID, strings.ToUpper(status), ev.Loan.Principal),
				fmt.Sprintf("Purpose: %s. Status: %s.", ev.Loan.Purpose, status),
				map[string]any{"loanId": ev.Loan.ID, "status": status},
			)
		}
		return nil
	})

	events.Listen(func(ctx context.Context, ev AccountStatusChangedEvent) error {
		e.invalidateBranchCache(ctx)
		broadcast.Publish("private-managers", "account.status", ev.Account)
		if u, ok := e.userByID(ev.Account.OwnerID); ok {
			e.pushNotification(ctx, u.ID, u.Email, u.WebhookURL, "account.status",
				fmt.Sprintf("Account %s is now %s", ev.Account.Number, strings.ToUpper(ev.Account.Status)),
				ev.Reason,
				map[string]any{"accountNo": ev.Account.Number, "status": ev.Account.Status},
			)
		}
		return nil
	})

	events.Listen(func(ctx context.Context, ev KYCReviewedEvent) error {
		e.invalidateBranchCache(ctx)
		if u, ok := e.userByID(ev.Doc.UserID); ok {
			e.pushNotification(ctx, u.ID, u.Email, u.WebhookURL, "kyc.reviewed",
				fmt.Sprintf("KYC Document %s: %s", ev.Doc.DocNumber, strings.ToUpper(ev.Doc.Status)),
				ev.Doc.ReviewNote,
				map[string]any{"docId": ev.Doc.ID, "status": ev.Doc.Status},
			)
		}
		return nil
	})

	events.Listen(func(ctx context.Context, ev AlertCreatedEvent) error {
		e.invalidateBranchCache(ctx)
		broadcast.Publish("private-managers", "alert.created", ev.Alert)
		broadcast.Publish("bank-feed", "alert.created", map[string]any{
			"alertId": ev.Alert.ID, "severity": ev.Alert.Severity, "accountNo": ev.Alert.AccountNo,
		})
		return nil
	})
}

// --- Background Queue Jobs (src/queue) ---

func (e *BankEngine) registerJobs() {
	queue.Register("generate_statement", func(ctx context.Context, job GenerateStatementJob) error {
		ctx, sp := trace.Start(ctx, "job.generate_statement", trace.Attr("export_id", job.ExportID))
		defer sp.End()

		e.mu.RLock()
		var acc Account
		found := false
		for _, a := range e.accounts {
			if a.ID == job.AccountID {
				acc = a
				found = true
				break
			}
		}
		var rows []LedgerEntry
		for _, le := range e.ledger {
			if le.AccountID == job.AccountID {
				rows = append(rows, le)
			}
		}
		e.mu.RUnlock()
		if !found {
			return fmt.Errorf("account %s not found", job.AccountID)
		}

		var buf strings.Builder
		w := csv.NewWriter(&buf)
		_ = w.Write([]string{"EntryID", "Timestamp", "AccountNo", "Type", "Amount", "BalanceAfter", "Reference", "Counterparty", "Memo"})
		for _, le := range rows {
			_ = w.Write([]string{
				le.ID, le.CreatedAt, le.AccountNo, le.Type,
				fmt.Sprintf("%.2f", le.Amount),
				fmt.Sprintf("%.2f", le.BalanceAfter),
				le.Reference, le.Counterparty, le.Memo,
			})
		}
		w.Flush()

		key := fmt.Sprintf("statements/%s-%s.csv", acc.Number, job.ExportID)
		if err := e.disk.Put(ctx, key, []byte(buf.String())); err != nil {
			sp.RecordError(err)
			return err
		}
		signed := storage.SignedURL("/files", key, 2*time.Hour)

		e.mu.Lock()
		for i := range e.exports {
			if e.exports[i].ID == job.ExportID {
				e.exports[i].StorageKey = key
				e.exports[i].SignedURL = signed
				e.exports[i].RowCount = len(rows)
				e.exports[i].Status = "ready"
				break
			}
		}
		e.saveLocked()
		e.mu.Unlock()

		if u, ok := e.userByID(job.UserID); ok {
			e.pushNotification(ctx, u.ID, u.Email, u.WebhookURL, "statement.ready",
				fmt.Sprintf("Statement Ready for %s", acc.Number),
				fmt.Sprintf("Export %s generated (%d entries). Download via signed URL.", job.ExportID, len(rows)),
				map[string]any{"signedUrl": signed},
			)
		}
		return nil
	})

	queue.Register("send_receipt_email", func(ctx context.Context, job SendReceiptEmailJob) error {
		ctx, sp := trace.Start(ctx, "job.send_receipt_email", trace.Attr("ref", job.Ref))
		defer sp.End()

		msg := mail.New().
			SetFrom("receipts@meridian.bank").
			AddTo(job.ToEmail).
			SetSubject(job.Subject).
			SetText(fmt.Sprintf("%s\nReference: %s\nAmount: $%.2f\n%s", job.Headline, job.Ref, job.Amount, job.Detail))

		e.mu.RLock()
		renderer := e.emailRenderer
		e.mu.RUnlock()
		if renderer != nil {
			msg.SetNode(renderer(job.ToName, job.Headline, job.Ref, job.Detail, job.Amount))
		} else {
			node := lyn.Element("div", []lyn.Attr{{Name: "style", Value: "font-family:sans-serif;padding:16px"}},
				lyn.Element("h2", nil, lyn.Text(job.Headline)),
				lyn.Element("p", nil, lyn.Text(fmt.Sprintf("Hello %s, Ref %s — $%.2f", job.ToName, job.Ref, job.Amount))),
				lyn.Element("p", nil, lyn.Text(job.Detail)),
			)
			msg.SetNode(node)
		}
		return msg.Send(ctx)
	})

	queue.Register("compliance_screen", func(ctx context.Context, job ComplianceScreenJob) error {
		ctx, sp := trace.Start(ctx, "job.compliance_screen", trace.Attr("ref", job.ReferenceID))
		defer sp.End()

		if job.ForceFail {
			err := errors.New("upstream sanctions feed timeout (simulated dead-letter)")
			sp.RecordError(err)
			return err
		}
		res, err := service.Call[SanctionsResult](ctx, "fraud-engine", "fraud.CheckSanctions", job.ReferenceID)
		if err != nil {
			sp.RecordError(err)
			return err
		}
		if res.Match || job.Amount >= 15000 {
			e.mu.Lock()
			accNo := job.AccountID
			for _, a := range e.accounts {
				if a.ID == job.AccountID {
					accNo = a.Number
					break
				}
			}
			now := time.Now().UTC().Format(time.RFC3339)
			alert := FraudAlert{
				ID:          e.nextIDLocked("aml"),
				ReferenceID: job.ReferenceID,
				AccountID:   job.AccountID,
				AccountNo:   accNo,
				Amount:      job.Amount,
				RiskScore:   78,
				Severity:    "high",
				Reason:      fmt.Sprintf("Automated AML compliance trigger: %s ($%.2f)", res.Note, job.Amount),
				ReportedBy:  "compliance-worker",
				Status:      "open",
				CreatedAt:   now,
				UpdatedAt:   now,
			}
			e.alerts = append([]FraudAlert{alert}, e.alerts...)
			e.saveLocked()
			e.mu.Unlock()
			_ = events.Dispatch(ctx, AlertCreatedEvent{Alert: alert})
		}
		return nil
	})
}

// --- Durable Workflows (src/workflow) ---

func (e *BankEngine) registerWorkflows() {
	// 1. High-Value Wire Transfer Dual-Control Workflow:
	//    reserve-funds -> aml-screen -> AwaitEvent(clerk_reviewed) -> AwaitEvent(manager_decided) -> settle-wire
	workflow.Register("wire_approval", func(wf *workflow.Run, in WireWorkflowInput) error {
		_, err := workflow.Step(wf, "reserve-funds", func(ctx context.Context) (bool, error) {
			e.mu.Lock()
			defer e.mu.Unlock()
			w := e.findWireLocked(in.WireID)
			if w == nil {
				return false, fmt.Errorf("wire %s not found", in.WireID)
			}
			src := e.findAccountLocked(w.FromAccountID)
			if src == nil {
				return false, fmt.Errorf("source account %s not found", w.FromAccountID)
			}
			if src.Available() < w.Amount {
				return false, fmt.Errorf("insufficient available balance for wire hold")
			}
			src.HeldAmount = round2(src.HeldAmount + w.Amount)
			w.Status = "awaiting_clerk"
			w.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			e.saveLocked()
			return true, nil
		})
		if err != nil {
			return err
		}

		_, err = workflow.Step(wf, "aml-screen", func(ctx context.Context) (SanctionsResult, error) {
			e.mu.RLock()
			w := e.findWireLocked(in.WireID)
			memo := ""
			if w != nil {
				memo = w.Memo
			}
			e.mu.RUnlock()
			return service.Call[SanctionsResult](ctx, "fraud-engine", "fraud.CheckSanctions", memo)
		})
		if err != nil {
			return err
		}

		// Stage 1: Clerk verification
		clerkDec, err := workflow.AwaitEvent[StageDecision](wf, "clerk_reviewed")
		if err != nil {
			return err
		}
		if !clerkDec.Approved {
			_, err = workflow.Step(wf, "release-hold-clerk-reject", func(ctx context.Context) (bool, error) {
				return e.finalizeWireRejection(ctx, in.WireID, clerkDec.ActorID, clerkDec.Note, "clerk")
			})
			return err
		}

		_, err = workflow.Step(wf, "advance-to-manager", func(ctx context.Context) (bool, error) {
			e.mu.Lock()
			w := e.findWireLocked(in.WireID)
			if w == nil {
				e.mu.Unlock()
				return false, fmt.Errorf("wire %s not found", in.WireID)
			}
			w.Status = "awaiting_manager"
			w.ClerkID = clerkDec.ActorID
			w.ClerkNote = clerkDec.Note
			w.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			wireCopy := *w
			e.saveLocked()
			e.mu.Unlock()
			broadcast.Publish("private-managers", "wire.awaiting_manager", wireCopy)
			return true, nil
		})
		if err != nil {
			return err
		}

		// Stage 2: Branch Manager dual-control approval
		mgrDec, err := workflow.AwaitEvent[StageDecision](wf, "manager_decided")
		if err != nil {
			return err
		}
		if !mgrDec.Approved {
			_, err = workflow.Step(wf, "release-hold-manager-reject", func(ctx context.Context) (bool, error) {
				return e.finalizeWireRejection(ctx, in.WireID, mgrDec.ActorID, mgrDec.Note, "manager")
			})
			return err
		}

		_, err = workflow.Step(wf, "settle-wire", func(ctx context.Context) (bool, error) {
			return e.finalizeWireSettlement(ctx, in.WireID, mgrDec.ActorID, mgrDec.Note)
		})
		return err
	})

	// 2. Customer Loan Origination Durable Workflow:
	//    underwrite-credit -> AwaitEvent(clerk_underwritten) -> AwaitEvent(manager_approved) -> disburse-loan
	workflow.Register("loan_origination", func(wf *workflow.Run, in LoanWorkflowInput) error {
		_, err := workflow.Step(wf, "underwrite-credit", func(ctx context.Context) (int, error) {
			e.mu.Lock()
			defer e.mu.Unlock()
			ln := e.findLoanLocked(in.LoanID)
			if ln == nil {
				return 0, fmt.Errorf("loan %s not found", in.LoanID)
			}
			score := 690
			for _, a := range e.accounts {
				if a.OwnerID == ln.ApplicantID {
					score += int(math.Min(80, a.Balance/1000))
				}
			}
			if score > 830 {
				score = 830
			}
			ln.CreditScore = score
			ln.Status = "awaiting_clerk"
			ln.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			e.saveLocked()
			return score, nil
		})
		if err != nil {
			return err
		}

		clerkDec, err := workflow.AwaitEvent[StageDecision](wf, "clerk_underwritten")
		if err != nil {
			return err
		}
		if !clerkDec.Approved {
			_, err = workflow.Step(wf, "decline-loan-clerk", func(ctx context.Context) (bool, error) {
				return e.finalizeLoanDecision(ctx, in.LoanID, false, clerkDec.ActorID, clerkDec.Note, "clerk")
			})
			return err
		}

		_, err = workflow.Step(wf, "escalate-loan-manager", func(ctx context.Context) (bool, error) {
			e.mu.Lock()
			ln := e.findLoanLocked(in.LoanID)
			if ln == nil {
				e.mu.Unlock()
				return false, fmt.Errorf("loan %s not found", in.LoanID)
			}
			ln.Status = "awaiting_manager"
			ln.ClerkID = clerkDec.ActorID
			ln.ClerkNote = clerkDec.Note
			ln.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			loanCopy := *ln
			e.saveLocked()
			e.mu.Unlock()
			broadcast.Publish("private-managers", "loan.awaiting_manager", loanCopy)
			return true, nil
		})
		if err != nil {
			return err
		}

		mgrDec, err := workflow.AwaitEvent[StageDecision](wf, "manager_approved")
		if err != nil {
			return err
		}
		_, err = workflow.Step(wf, "disburse-loan", func(ctx context.Context) (bool, error) {
			return e.finalizeLoanDecision(ctx, in.LoanID, mgrDec.Approved, mgrDec.ActorID, mgrDec.Note, "manager")
		})
		return err
	})
}

func (e *BankEngine) finalizeWireRejection(ctx context.Context, wireID, actorID, note, stage string) (bool, error) {
	e.mu.Lock()
	w := e.findWireLocked(wireID)
	if w == nil {
		e.mu.Unlock()
		return false, fmt.Errorf("wire %s not found", wireID)
	}
	if src := e.findAccountLocked(w.FromAccountID); src != nil {
		src.HeldAmount = math.Max(0, round2(src.HeldAmount-w.Amount))
	}
	w.Status = "rejected"
	if stage == "clerk" {
		w.ClerkID = actorID
		w.ClerkNote = note
	} else {
		w.ManagerID = actorID
		w.ManagerNote = note
	}
	w.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	wireCopy := *w
	e.saveLocked()
	e.mu.Unlock()

	e.recordAudit(ctx, actorID, stage, "wire.reject", wireID, note)
	_ = events.Dispatch(ctx, WireSettledEvent{Wire: wireCopy, Approved: false})
	return true, nil
}

func (e *BankEngine) finalizeWireSettlement(ctx context.Context, wireID, managerID, note string) (bool, error) {
	e.mu.Lock()
	w := e.findWireLocked(wireID)
	if w == nil {
		e.mu.Unlock()
		return false, fmt.Errorf("wire %s not found", wireID)
	}
	src := e.findAccountLocked(w.FromAccountID)
	dst := e.findAccountLocked(w.ToAccountID)
	if src == nil || dst == nil {
		e.mu.Unlock()
		return false, errors.New("wire account missing during settlement")
	}
	src.HeldAmount = math.Max(0, round2(src.HeldAmount-w.Amount))
	src.Balance = round2(src.Balance - w.Amount)
	dst.Balance = round2(dst.Balance + w.Amount)
	now := time.Now().UTC().Format(time.RFC3339)

	outEntry := LedgerEntry{
		ID: e.nextIDLocked("led"), AccountID: src.ID, AccountNo: src.Number, OwnerID: src.OwnerID,
		Type: "wire_out", Amount: -w.Amount, BalanceAfter: src.Balance, Reference: w.ID,
		Counterparty: dst.Number + " (" + dst.OwnerName + ")", Memo: w.Memo,
		ActorID: managerID, ActorRole: RoleManager, RiskScore: w.RiskScore, CreatedAt: now,
	}
	inEntry := LedgerEntry{
		ID: e.nextIDLocked("led"), AccountID: dst.ID, AccountNo: dst.Number, OwnerID: dst.OwnerID,
		Type: "wire_in", Amount: w.Amount, BalanceAfter: dst.Balance, Reference: w.ID,
		Counterparty: src.Number + " (" + src.OwnerName + ")", Memo: w.Memo,
		ActorID: managerID, ActorRole: RoleManager, RiskScore: w.RiskScore, CreatedAt: now,
	}
	e.ledger = append([]LedgerEntry{inEntry, outEntry}, e.ledger...)
	w.Status = "settled"
	w.ManagerID = managerID
	w.ManagerNote = note
	w.UpdatedAt = now
	wireCopy := *w
	e.saveLocked()
	e.mu.Unlock()

	e.appendSQL(ctx, outEntry)
	e.appendSQL(ctx, inEntry)
	e.recordAudit(ctx, managerID, RoleManager, "wire.settle", w.ID, fmt.Sprintf("Settled $%.2f from %s to %s", w.Amount, w.FromAccountNo, w.ToAccountNo))
	_ = events.Dispatch(ctx, WireSettledEvent{Wire: wireCopy, Approved: true})
	return true, nil
}

func (e *BankEngine) finalizeLoanDecision(ctx context.Context, loanID string, approved bool, actorID, note, stage string) (bool, error) {
	e.mu.Lock()
	ln := e.findLoanLocked(loanID)
	if ln == nil {
		e.mu.Unlock()
		return false, fmt.Errorf("loan %s not found", loanID)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if stage == "clerk" {
		ln.ClerkID = actorID
		ln.ClerkNote = note
	} else {
		ln.ManagerID = actorID
		ln.ManagerNote = note
	}
	ln.UpdatedAt = now

	var disbursedEntry *LedgerEntry
	if approved {
		acc := e.findAccountLocked(ln.TargetAccount)
		if acc == nil {
			e.mu.Unlock()
			return false, errors.New("loan target account not found")
		}
		acc.Balance = round2(acc.Balance + ln.Principal)
		le := LedgerEntry{
			ID: e.nextIDLocked("led"), AccountID: acc.ID, AccountNo: acc.Number, OwnerID: acc.OwnerID,
			Type: "loan_disbursement", Amount: ln.Principal, BalanceAfter: acc.Balance,
			Reference: ln.ID, Counterparty: "Meridian Credit Desk", Memo: "Loan disbursement: " + ln.Purpose,
			ActorID: actorID, ActorRole: RoleManager, CreatedAt: now,
		}
		e.ledger = append([]LedgerEntry{le}, e.ledger...)
		disbursedEntry = &le
		ln.Status = "disbursed"
	} else {
		ln.Status = "declined"
	}
	loanCopy := *ln
	e.saveLocked()
	e.mu.Unlock()

	if disbursedEntry != nil {
		e.appendSQL(ctx, *disbursedEntry)
	}
	e.recordAudit(ctx, actorID, stage, "loan."+loanCopy.Status, loanCopy.ID, note)
	_ = events.Dispatch(ctx, LoanDisbursedEvent{Loan: loanCopy, Approved: approved})
	return true, nil
}

// --- Scheduled Cron Tasks (src/schedule) ---

func (e *BankEngine) registerSchedules() {
	schedule.Default.Call("eod-savings-interest", func(ctx context.Context) error {
		_, err := e.AccrueSavingsInterest(ctx, "scheduler")
		return err
	}).DailyAt("23:55").WithoutOverlapping()

	schedule.Default.Call("reconcile-branch-vault", func(ctx context.Context) error {
		ctx, sp := trace.Start(ctx, "schedule.reconcile_vault")
		defer sp.End()
		e.invalidateBranchCache(ctx)
		sum, err := e.GetBranchSummary(ctx)
		if err != nil {
			return err
		}
		e.recordAudit(ctx, "scheduler", "system", "vault.reconcile", "branch",
			fmt.Sprintf("Reconciled %d active accounts, total deposits $%.2f, held $%.2f", sum.ActiveAccounts, sum.TotalDeposits, sum.TotalHeld))
		return nil
	}).Hourly().WithoutOverlapping()

	schedule.Default.Call("tick-sleeping-workflows", func(ctx context.Context) error {
		_, err := workflow.Default.Tick(ctx)
		return err
	}).EveryFifteenMinutes().WithoutOverlapping()
}

// --- Internal helpers ---

func (e *BankEngine) userByID(id string) (BankUser, bool) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	for _, u := range e.users {
		if u.ID == id {
			return u, true
		}
	}
	return BankUser{}, false
}

func (e *BankEngine) findAccountLocked(idOrNo string) *Account {
	for i := range e.accounts {
		if e.accounts[i].ID == idOrNo || strings.EqualFold(e.accounts[i].Number, idOrNo) {
			return &e.accounts[i]
		}
	}
	return nil
}

func (e *BankEngine) findWireLocked(id string) *WireTransfer {
	for i := range e.wires {
		if e.wires[i].ID == id {
			return &e.wires[i]
		}
	}
	return nil
}

func (e *BankEngine) findLoanLocked(id string) *LoanApplication {
	for i := range e.loans {
		if e.loans[i].ID == id {
			return &e.loans[i]
		}
	}
	return nil
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

// WaitQueueIdle drains all bank queues synchronously (helpful in tests and immediate UI refreshes).
func (e *BankEngine) DrainQueues(ctx context.Context) int {
	total := 0
	for _, q := range []string{"default", "emails", "statements", "compliance"} {
		for {
			did, _ := queue.Default.ProcessNext(ctx, q)
			if !did {
				break
			}
			total++
		}
	}
	return total
}

// SortUsers returns a copy of all seeded users ordered by role then name.
func (e *BankEngine) ListBankUsers() []BankUser {
	e.mu.RLock()
	defer e.mu.RUnlock()
	out := make([]BankUser, len(e.users))
	copy(out, e.users)
	sort.SliceStable(out, func(i, j int) bool {
		order := map[string]int{RoleCustomer: 1, RoleClerk: 2, RoleManager: 3}
		if order[out[i].Role] != order[out[j].Role] {
			return order[out[i].Role] < order[out[j].Role]
		}
		return out[i].Name < out[j].Name
	})
	return out
}
