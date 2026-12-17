package queue

import (
	"encoding/json"
	"strings"
	"testing"
)

// H-40: progress is published to browsers (docs/queue.md). In production the error text of a failed job,
// with whatever host, path or SQL it names, must stay on the server.
func TestH40JobErrorsStayOnTheServerInProduction(t *testing.T) {
	info := ProgressInfo{JobID: "7", Status: "failed", Progress: 40, Error: "dial tcp 10.1.2.3:5432: connection refused"}
	b, err := json.Marshal(info)
	if err != nil || !strings.Contains(string(b), "10.1.2.3") {
		t.Fatalf("development: %s %v", b, err)
	}
	t.Setenv("APP_ENV", "production")
	b, err = json.Marshal(info)
	if err != nil || strings.Contains(string(b), "10.1.2.3") || !strings.Contains(string(b), `"status":"failed"`) || !strings.Contains(string(b), `"progress":40`) {
		t.Fatalf("production: %s %v", b, err)
	}
	if !strings.Contains(string(b), `"error":"`) {
		t.Fatalf("the page can't tell that the job failed: %s", b)
	}
}
