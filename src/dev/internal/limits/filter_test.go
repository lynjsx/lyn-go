package limits

import (
	"maps"
	"os"
	"os/exec"
	"slices"
	"testing"
)

// run is what the filter answers to a call, as the kernel would run it.
func run(t *testing.T, ops []instruction, arch, call uint32, argument uint32) uint32 {
	t.Helper()
	data := map[uint32]uint32{0: call, 4: arch, 16: argument}
	var a uint32
	for i := 0; i < len(ops); i++ {
		op, hit := ops[i], false
		switch op.code {
		case load:
			a = data[op.k]
			continue
		case give:
			return op.k
		case equal:
			hit = a == op.k
		case atLeast:
			hit = a >= op.k
		case anyBit:
			hit = a&op.k != 0
		default:
			t.Fatalf("instruction %d: %v", i, op)
		}
		if hit {
			i += int(op.jt)
		} else {
			i += int(op.jf)
		}
	}
	t.Fatal("the filter has no end")
	return 0
}

func TestFilter(t *testing.T) {
	// By their numbers: opening, making, changing or deleting a file, a connection, a program, another process
	refused := map[string]map[string]uint32{
		"amd64": {"open": 2, "openat": 257, "openat2": 437, "creat": 85, "truncate": 76, "ftruncate": 77, "unlink": 87, "unlinkat": 263,
			"rename": 82, "chmod": 90, "mkdir": 83, "readlink": 89, "socket": 41, "connect": 42, "bind": 49, "sendto": 44, "sendmsg": 46, "execve": 59, "execveat": 322,
			"fork": 57, "vfork": 58, "kill": 62, "tkill": 200, "ptrace": 101, "process_vm_readv": 310, "process_vm_writev": 311, "io_uring_setup": 425,
			"prctl": 157, "seccomp": 317, "mount": 165, "bpf": 321, "memfd_create": 319, "pidfd_open": 434, "prlimit64": 302, "ioctl": 16, "stat": 4},
		"arm64": {"openat": 56, "openat2": 437, "truncate": 45, "ftruncate": 46, "unlinkat": 35, "renameat": 38, "fchmodat": 53, "mkdirat": 34, "socket": 198,
			"connect": 203, "bind": 200, "sendto": 206, "sendmsg": 211, "execve": 221, "execveat": 281, "kill": 129, "tkill": 130, "ptrace": 117,
			"process_vm_readv": 270, "process_vm_writev": 271, "io_uring_setup": 425, "prctl": 167, "seccomp": 277, "mount": 40, "bpf": 280,
			"memfd_create": 279, "pidfd_open": 434, "prlimit64": 261, "ioctl": 29},
	}
	for name, m := range machines {
		ops := m.filter(77)
		if len(ops) > 4096 {
			t.Errorf("%s: the kernel takes 4,096 instructions, not %d", name, len(ops))
		}
		if numbers := slices.Sorted(maps.Values(m.calls)); len(slices.Compact(numbers)) != len(m.calls) {
			t.Errorf("%s: two calls have one number", name)
		}
		for call, number := range m.calls {
			want := uint32(allow)
			switch call {
			case "clone", "tgkill":
				want = eperm
			case "clone3":
				want = enosys
			}
			if got := run(t, ops, m.arch, number, 0); got != want {
				t.Errorf("%s: %s = %#x", name, call, got)
			}
		}
		if len(refused[name]) < 20 {
			t.Errorf("%s: what is refused isn't tested", name)
		}
		for call, number := range refused[name] {
			if got := run(t, ops, m.arch, number, 77); got != eperm {
				t.Errorf("%s: %s = %#x", name, call, got)
			}
		}
		for _, c := range []struct {
			call     string
			argument uint32
			want     uint32
		}{
			{"clone", cloneThread | 0x100, allow}, {"clone", 0x01200011, eperm}, {"clone", 17, eperm}, // a thread; a fork
			{"tgkill", 77, allow}, {"tgkill", 78, eperm}, {"tgkill", 1, eperm},
		} {
			if got := run(t, ops, m.arch, m.calls[c.call], c.argument); got != c.want {
				t.Errorf("%s: %s(%#x) = %#x", name, c.call, c.argument, got)
			}
		}
		if got := run(t, ops, 0x40000003, m.calls["read"], 0); got != kill { // the numbers of another machine
			t.Errorf("%s: another machine's call = %#x", name, got)
		}
	}
	amd := machines["amd64"]
	if got := run(t, amd.filter(77), amd.arch, 0x40000000|amd.calls["read"], 0); got != eperm {
		t.Errorf("an x32 call = %#x", got)
	}
}

// The memory limit and standard output, in a process of its own: Begin holds for good.
func TestBegin(t *testing.T) {
	if os.Getenv("LYN_TEST_LIMITS") != "" {
		Begin()
		_, _ = os.Stdout.WriteString("printed\n")
		_, _ = Page.WriteString("the page\n")
		var kept [][]byte
		for {
			b := make([]byte, 8<<20)
			for i := range b {
				b[i] = 1
			}
			kept = append(kept, b)
			if len(kept) > 250 {
				_, _ = Page.WriteString("2 GB\n")
				os.Exit(0)
			}
		}
	}
	cmd := exec.Command(os.Args[0], "-test.run=TestBegin$")
	cmd.Env = append(os.Environ(), "LYN_TEST_LIMITS=1")
	out, err := cmd.Output()
	exit, _ := err.(*exec.ExitError)
	if exit == nil || exit.ExitCode() != 1 || string(out) != "the page\n" || string(exit.Stderr) != "printed\nit takes more than 512 MB of memory\n" {
		t.Errorf("%v %q %+v", err, out, exit)
	}
}
