package cache_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/src/cache"
)

func TestMemoryEntries(t *testing.T) {
	ctx := context.Background()
	m := cache.NewMemoryStore()
	for _, k := range []string{"b", "a", "ü 😀", "c"} {
		if err := m.Put(ctx, k, []byte("12345"), 0); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.Put(ctx, "gone", []byte("x"), time.Nanosecond); err != nil {
		t.Fatal(err)
	}
	if err := m.Put(ctx, "soon", []byte("x"), time.Hour); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	all, err := m.Entries(ctx, 0)
	if err != nil || len(all) != 5 || all[0].Key != "a" || all[0].Bytes != 5 || all[0].ExpiresAt != nil || all[3].Key != "soon" || all[4].Key != "ü 😀" {
		t.Fatalf("%+v %v", all, err)
	}
	if left := *all[3].ExpiresAt - time.Now().Unix(); left < 3590 || left > 3601 {
		t.Errorf("soon expires in %d seconds", left)
	}
	if two, _ := m.Entries(ctx, 2); len(two) != 2 || two[1].Key != "b" {
		t.Errorf("the first two: %+v", two)
	}
}

func TestDatabaseEntries(t *testing.T) {
	ctx := context.Background()
	for _, driver := range []string{"cachestub", "cachestub_postgres", "cachestub_mysql", "cachestub_sqlsrv"} {
		t.Run(driver, func(t *testing.T) {
			conn, stub := openCacheStubConnDriver(t, driver, "db_entries_"+driver)
			d := cache.NewDatabaseStore(conn)
			if got, err := d.Entries(ctx, 10); err != nil || got == nil || len(got) != 0 {
				t.Fatalf("an empty cache = %#v %v", got, err)
			}
			if err := d.Put(ctx, "forever", []byte("12345"), 0); err != nil {
				t.Fatal(err)
			}
			stub.resetRecorded()
			got, err := d.Entries(ctx, 10)
			if err != nil || len(got) != 1 || got[0].Key != "forever" || got[0].Bytes != 5 || got[0].ExpiresAt != nil {
				t.Fatalf("%+v %v", got, err)
			}
			if err := d.Flush(ctx); err != nil {
				t.Fatal(err)
			}
			if err := d.Put(ctx, "soon", []byte("12"), time.Hour); err != nil {
				t.Fatal(err)
			}
			got, err = d.Entries(ctx, 0)
			if err != nil || len(got) != 1 || got[0].Bytes != 2 || got[0].ExpiresAt == nil || *got[0].ExpiresAt < time.Now().Unix()+3590 {
				t.Fatalf("%+v %v", got, err)
			}
			// The expired ones are left out by the database, before it counts to the limit
			var queries []string
			for _, q := range stub.recorded() {
				if strings.HasPrefix(q, "SELECT") {
					queries = append(queries, q)
				}
			}
			if len(queries) < 2 || !strings.Contains(queries[0], "WHERE") || !strings.Contains(queries[0], "OR") || !strings.Contains(queries[0], "ORDER BY") || !strings.Contains(queries[0], "10") || strings.Contains(queries[len(queries)-1], "10") {
				t.Errorf("queries %q", queries)
			}
			stub.mu.Lock()
			stub.queryErr = errors.New("connection reset")
			stub.mu.Unlock()
			if got, err := d.Entries(ctx, 10); err == nil || !strings.Contains(err.Error(), "connection reset") || got != nil {
				t.Errorf("a database that fails: %v %v", got, err)
			}
		})
	}
}

func TestDatabasePruneExpired(t *testing.T) {
	ctx := context.Background()
	conn, stub := openCacheStubConn(t, "db_prune")
	d := cache.NewDatabaseStore(conn)
	now := time.Now().Unix()
	stub.mu.Lock()
	for key, at := range map[string]int64{"forever": 0, "later": now + 60, "old": now - 60, "older": 1} {
		stub.rows[key] = cacheStubRow{key: key, value: "eA==", expiresAt: at}
	}
	stub.mu.Unlock()
	if n, err := d.PruneExpired(ctx); err != nil || n != 2 {
		t.Errorf("pruned %d %v", n, err)
	}
	if n, err := d.PruneExpired(ctx); err != nil || n != 0 {
		t.Errorf("pruned again %d %v", n, err)
	}
	stub.mu.Lock()
	_, forever := stub.rows["forever"]
	_, later := stub.rows["later"]
	left := len(stub.rows)
	stub.execErr = errors.New("read-only database")
	stub.mu.Unlock()
	if !forever || !later || left != 2 {
		t.Errorf("%d rows left", left)
	}
	if n, err := d.PruneExpired(ctx); n != 0 || err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Errorf("%d %v", n, err)
	}
}
