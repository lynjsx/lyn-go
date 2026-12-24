package limits

// The filter for Linux's seccomp: the calls that a Go program needs which computes and writes to what is open already.
// The kernel refuses every other one (EPERM), whatever the code does: opening, changing or deleting a file, a
// connection, another process. A list of what may go on, not of what is harmful.

type machine struct {
	arch    uint32            // AUDIT_ARCH_...
	seccomp uintptr           // the call that sets the filter
	x32     bool              // has a second set of numbers, which mean other calls
	calls   map[string]uint32 // by name; those in conditional are looked up too
}

var machines = map[string]machine{
	"amd64": {arch: 0xC000003E, seccomp: 317, x32: true, calls: map[string]uint32{
		"read": 0, "write": 1, "readv": 19, "writev": 20, "pread64": 17, "close": 3, "fstat": 5, "lseek": 8, "fcntl": 72,
		"mmap": 9, "mprotect": 10, "munmap": 11, "mremap": 25, "brk": 12, "madvise": 28, "mincore": 27,
		"futex": 202, "sched_yield": 24, "sched_getaffinity": 204, "restart_syscall": 219, "membarrier": 324,
		"set_robust_list": 273, "rseq": 334, "epoll_create1": 291, "epoll_wait": 232, "epoll_pwait": 281, "epoll_ctl": 233,
		"eventfd2": 290, "pipe2": 293, "nanosleep": 35, "clock_nanosleep": 230,
		"setitimer": 38, "timer_create": 222, "timer_settime": 223, "timer_delete": 226,
		"rt_sigaction": 13, "rt_sigprocmask": 14, "rt_sigreturn": 15, "sigaltstack": 131, "exit": 60, "exit_group": 231,
		"clock_gettime": 228, "gettimeofday": 96, "getrusage": 98, "getrandom": 318,
		"getpid": 39, "gettid": 186, "getuid": 102, "geteuid": 107, "getgid": 104, "getegid": 108,
		"clone": 56, "clone3": 435, "tgkill": 234,
	}},
	"arm64": {arch: 0xC00000B7, seccomp: 277, calls: map[string]uint32{
		"read": 63, "write": 64, "readv": 65, "writev": 66, "pread64": 67, "close": 57, "fstat": 80, "lseek": 62, "fcntl": 25,
		"mmap": 222, "mprotect": 226, "munmap": 215, "mremap": 216, "brk": 214, "madvise": 233, "mincore": 232,
		"futex": 98, "sched_yield": 124, "sched_getaffinity": 123, "restart_syscall": 128, "membarrier": 283,
		"set_robust_list": 99, "rseq": 293, "epoll_create1": 20, "epoll_pwait": 22, "epoll_ctl": 21,
		"eventfd2": 19, "pipe2": 59, "nanosleep": 101, "clock_nanosleep": 115,
		"setitimer": 103, "timer_create": 107, "timer_settime": 110, "timer_delete": 111,
		"rt_sigaction": 134, "rt_sigprocmask": 135, "rt_sigreturn": 139, "sigaltstack": 132, "exit": 93, "exit_group": 94,
		"clock_gettime": 113, "gettimeofday": 169, "getrusage": 165, "getrandom": 278,
		"getpid": 172, "gettid": 178, "getuid": 174, "geteuid": 175, "getgid": 176, "getegid": 177,
		"clone": 220, "clone3": 435, "tgkill": 131,
	}},
}

// instruction is the kernel's struct sock_filter.
type instruction struct {
	code   uint16
	jt, jf uint8
	k      uint32
}

const (
	load    = 0x20 // the word at k of struct seccomp_data: 0 the call, 4 the machine, 16 the first argument
	equal   = 0x15
	atLeast = 0x35
	anyBit  = 0x45
	give    = 0x06

	allow = 0x7FFF0000
	kill  = 0x80000000
	eperm = 0x00050000 | 1
	// clone3's flags can't be seen by a filter: "not there", and clone is used instead
	enosys = 0x00050000 | 38

	cloneThread = 0x10000 // a thread of this process, not a new one
)

// filter is the program for a machine and this process's id.
func (m machine) filter(pid uint32) []instruction {
	ops := []instruction{{load, 0, 0, 4}, {equal, 1, 0, m.arch}, {give, 0, 0, kill}, {load, 0, 0, 0}}
	if m.x32 {
		ops = append(ops, instruction{atLeast, 0, 1, 0x40000000}, instruction{give, 0, 0, eperm})
	}
	// only allows a call when its first argument passes
	only := func(name string, compare uint16, value uint32) {
		ops = append(ops, instruction{equal, 0, 4, m.calls[name]}, instruction{load, 0, 0, 16},
			instruction{compare, 0, 1, value}, instruction{give, 0, 0, allow}, instruction{give, 0, 0, eperm})
	}
	only("clone", anyBit, cloneThread)
	only("tgkill", equal, pid)
	ops = append(ops, instruction{equal, 0, 1, m.calls["clone3"]}, instruction{give, 0, 0, enosys})
	for name, number := range m.calls {
		if name != "clone" && name != "tgkill" && name != "clone3" {
			ops = append(ops, instruction{equal, 0, 1, number}, instruction{give, 0, 0, allow})
		}
	}
	return append(ops, instruction{give, 0, 0, eperm})
}
