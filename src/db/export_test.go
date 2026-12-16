package db

import (
	"testing"
	"time"
)

// SetLockPollForTest shortens the migration-lock poll interval for the duration of a test.
func SetLockPollForTest(t *testing.T, d time.Duration) {
	old := lockPoll
	lockPoll = d
	t.Cleanup(func() { lockPoll = old })
}
