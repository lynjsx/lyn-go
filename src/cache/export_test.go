package cache

// SetMemExpiredHookForTest installs the MemoryStore expired-read test seam.
func SetMemExpiredHookForTest(fn func()) { memExpiredHook = fn }
