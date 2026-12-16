package store

import (
	"strings"
	"sync"
	"time"
)

// Note on JSON field names:
// UI-facing structs intentionally use Go's default PascalCase JSON keys so `.lyng`
// expressions like `t.Title` and `t.Column` match identically in Go SSR and browser JS.

// Task represents a single card on the Kanban board.
type Task struct {
	ID        int
	Title     string
	Priority  string // "high", "medium", "low"
	Column    string // "todo", "doing", "done"
	Assignee  string
	CreatedAt string
}

// TaskResult is returned by task mutation RPCs.
type TaskResult struct {
	OK    bool
	Error string
	Tasks []Task
}

type boardStore struct {
	mu     sync.RWMutex
	nextID int
	tasks  []Task
}

var defaultStore = newSeededStore()

func seedTasks() []Task {
	return []Task{
		{
			ID:        1,
			Title:     "Compile .lyng components into single static Linux binary",
			Priority:  "high",
			Column:    "todo",
			Assignee:  "Elena Vance",
			CreatedAt: "2026-12-15",
		},
		{
			ID:        2,
			Title:     "Benchmark zero-JS SSR throughput under 10k concurrent readers",
			Priority:  "high",
			Column:    "todo",
			Assignee:  "Marcus Chen",
			CreatedAt: "2026-12-15",
		},
		{
			ID:        3,
			Title:     "Draft quickstart deployment guide for Fly.io and Railway",
			Priority:  "low",
			Column:    "todo",
			Assignee:  "Sofia Reyes",
			CreatedAt: "2026-12-15",
		},
		{
			ID:        4,
			Title:     "Wire HTML5 drag-and-drop card transitions to typed Go RPCs",
			Priority:  "high",
			Column:    "doing",
			Assignee:  "Priya Nair",
			CreatedAt: "2026-12-14",
		},
		{
			ID:        5,
			Title:     "Sync priority filter pills with shallow History API URLs",
			Priority:  "medium",
			Column:    "doing",
			Assignee:  "Devon Brooks",
			CreatedAt: "2026-12-14",
		},
		{
			ID:        6,
			Title:     "Verify dark and light theme persistence across SPA routes",
			Priority:  "medium",
			Column:    "doing",
			Assignee:  "Elena Vance",
			CreatedAt: "2026-12-14",
		},
		{
			ID:        7,
			Title:     "Embed public stylesheet for zero-dependency binary deploys",
			Priority:  "medium",
			Column:    "done",
			Assignee:  "Marcus Chen",
			CreatedAt: "2026-12-13",
		},
		{
			ID:        8,
			Title:     "Ship static /about route with 0 bytes of component JavaScript",
			Priority:  "low",
			Column:    "done",
			Assignee:  "Priya Nair",
			CreatedAt: "2026-12-13",
		},
	}
}

func newSeededStore() *boardStore {
	seed := seedTasks()
	return &boardStore{
		nextID: len(seed) + 1,
		tasks:  seed,
	}
}

func (s *boardStore) snapshotLocked() []Task {
	out := make([]Task, len(s.tasks))
	copy(out, s.tasks)
	return out
}

// List returns a thread-safe copy of all tasks in board order.
func List() []Task {
	defaultStore.mu.RLock()
	defer defaultStore.mu.RUnlock()
	return defaultStore.snapshotLocked()
}

// Create validates and appends a new task in the "todo" column.
func Create(title, priority, assignee string) TaskResult {
	cleanTitle := strings.TrimSpace(title)
	if len(cleanTitle) < 2 {
		return TaskResult{OK: false, Error: "Task title must be at least 2 characters.", Tasks: List()}
	}
	if len(cleanTitle) > 120 {
		return TaskResult{OK: false, Error: "Task title must be 120 characters or fewer.", Tasks: List()}
	}

	prio := strings.ToLower(strings.TrimSpace(priority))
	switch prio {
	case "high", "medium", "low":
	default:
		prio = "medium"
	}

	cleanAssignee := strings.TrimSpace(assignee)
	if cleanAssignee == "" {
		cleanAssignee = "Unassigned"
	}
	if len(cleanAssignee) > 48 {
		cleanAssignee = cleanAssignee[:48]
	}

	defaultStore.mu.Lock()
	defer defaultStore.mu.Unlock()

	t := Task{
		ID:        defaultStore.nextID,
		Title:     cleanTitle,
		Priority:  prio,
		Column:    "todo",
		Assignee:  cleanAssignee,
		CreatedAt: time.Now().Format("2006-01-02"),
	}
	defaultStore.nextID++
	defaultStore.tasks = append([]Task{t}, defaultStore.tasks...)
	return TaskResult{OK: true, Tasks: defaultStore.snapshotLocked()}
}

// Move moves a task by ID into target column ("todo", "doing", "done").
func Move(id int, column string) TaskResult {
	col := strings.ToLower(strings.TrimSpace(column))
	switch col {
	case "todo", "doing", "done":
	default:
		return TaskResult{OK: false, Error: "Invalid target column.", Tasks: List()}
	}

	defaultStore.mu.Lock()
	defer defaultStore.mu.Unlock()

	found := false
	for i := range defaultStore.tasks {
		if defaultStore.tasks[i].ID == id {
			defaultStore.tasks[i].Column = col
			found = true
			break
		}
	}
	if !found {
		return TaskResult{OK: false, Error: "Task not found.", Tasks: defaultStore.snapshotLocked()}
	}
	return TaskResult{OK: true, Tasks: defaultStore.snapshotLocked()}
}

// Delete removes a task by ID.
func Delete(id int) TaskResult {
	defaultStore.mu.Lock()
	defer defaultStore.mu.Unlock()

	idx := -1
	for i := range defaultStore.tasks {
		if defaultStore.tasks[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return TaskResult{OK: false, Error: "Task not found.", Tasks: defaultStore.snapshotLocked()}
	}
	defaultStore.tasks = append(defaultStore.tasks[:idx], defaultStore.tasks[idx+1:]...)
	return TaskResult{OK: true, Tasks: defaultStore.snapshotLocked()}
}

// Reset restores the pre-seeded demo tasks.
func Reset() []Task {
	defaultStore.mu.Lock()
	defer defaultStore.mu.Unlock()
	seed := seedTasks()
	defaultStore.tasks = seed
	defaultStore.nextID = len(seed) + 1
	return defaultStore.snapshotLocked()
}
