package jail

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os/exec"
	"runtime"
	"sync"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	read = unix.LANDLOCK_ACCESS_FS_READ_FILE | unix.LANDLOCK_ACCESS_FS_READ_DIR
	// Everything that Landlock can refuse, up to the version of Linux 6.12.
	everything = unix.LANDLOCK_ACCESS_FS_IOCTL_DEV<<1 - 1
	oldest     = 6
)

// Start is cmd.Start with limits that the program and its children can never leave.
//
// Landlock and seccomp count for one thread and what it starts. So a thread sets them for itself, starts
// the program, and ends. Go never makes another thread from one that is locked to a goroutine. This needs
// no rights and no user namespace, which Ubuntu refuses, and it takes well under a millisecond.
func Start(cmd *exec.Cmd, files Files) error {
	done := make(chan error)
	go func() {
		runtime.LockOSThread() // and never unlock: the thread ends with this function
		err := limit(files)
		if err != nil {
			err = fmt.Errorf("no jail for %s: %w", cmd.Path, err)
		} else {
			err = cmd.Start()
		}
		done <- err
	}()
	return <-done
}

// version is that of Landlock. Without it, for example on a kernel that somebody made, ffmpeg still
// runs, because without the sound and the detection the recorder is of less use.
var version = sync.OnceValue(func() int {
	v, _, err := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, unix.LANDLOCK_CREATE_RULESET_VERSION)
	if err != 0 || v < oldest {
		slog.Error("this kernel cannot lock ffmpeg in, so it can open the files of the recorder", "landlock", int(v), "error", err)
		return 0
	}
	return int(v)
})

func limit(files Files) error {
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return err
	}
	if version() > 0 {
		if err := onlyFiles(files); err != nil {
			return err
		}
	}
	program := unix.SockFprog{Len: uint16(len(filter)), Filter: &filter[0]}
	if _, _, err := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, 0, uintptr(unsafe.Pointer(&program))); err != 0 {
		return err
	}
	return nil
}

func onlyFiles(files Files) error {
	rules := unix.LandlockRulesetAttr{Handled_access_fs: everything, Scoped: unix.LANDLOCK_SCOPE_SIGNAL | unix.LANDLOCK_SCOPE_ABSTRACT_UNIX_SOCKET}
	// An older kernel does not know the fields after Scoped.
	fd, _, code := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&rules)), unsafe.Offsetof(rules.Scoped)+unsafe.Sizeof(rules.Scoped), 0)
	if code != 0 {
		return code
	}
	defer unix.Close(int(fd))
	var problem error
	allow := func(access uint64, paths ...string) {
		for _, path := range paths {
			if err := allow(int(fd), path, access); err != nil && !errors.Is(err, fs.ErrNotExist) {
				problem = errors.Join(problem, fmt.Errorf("%s: %w", path, err))
			}
		}
	}
	allow(read|unix.LANDLOCK_ACCESS_FS_EXECUTE, "/usr")
	allow(read, "/etc/ld.so.cache")
	allow(read|unix.LANDLOCK_ACCESS_FS_WRITE_FILE, "/dev/null")
	if files.Graphics != "" {
		allow(read|unix.LANDLOCK_ACCESS_FS_WRITE_FILE|unix.LANDLOCK_ACCESS_FS_IOCTL_DEV, files.Graphics)
		allow(read, "/sys/devices", "/sys/dev/char") // which chip it is
	}
	allow(read, files.Read...)
	allow(read|unix.LANDLOCK_ACCESS_FS_WRITE_FILE|unix.LANDLOCK_ACCESS_FS_TRUNCATE, files.Write...)
	if problem != nil {
		return problem
	}
	if _, _, code := unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, fd, 0, 0); code != 0 {
		return code
	}
	return nil
}

func allow(rules int, path string, access uint64) error {
	file, err := unix.Open(path, unix.O_PATH|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(file)
	var info unix.Stat_t
	if err := unix.Fstat(file, &info); err != nil {
		return err
	}
	if info.Mode&unix.S_IFMT != unix.S_IFDIR {
		access &^= unix.LANDLOCK_ACCESS_FS_READ_DIR
	}
	rule := unix.LandlockPathBeneathAttr{Allowed_access: access, Parent_fd: int32(file)}
	if _, _, code := unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, uintptr(rules), unix.LANDLOCK_RULE_PATH_BENEATH, uintptr(unsafe.Pointer(&rule)), 0, 0, 0); code != 0 {
		return code
	}
	return nil
}

// refused are the system calls that Landlock does not cover. The user of ffmpeg is the one of the
// recorder, so without this it could take the rights to a folder away, or give the recorder no time. The
// numbers are the arguments that have to be 0, which is "this process", for the call to pass.
var refused = []struct {
	call   uint32
	unless []uint32
}{
	{call: unix.SYS_SOCKET},
	{call: unix.SYS_IO_URING_SETUP}, // makes sockets too, and seccomp does not see it
	{call: unix.SYS_CHMOD}, {call: unix.SYS_FCHMOD}, {call: unix.SYS_FCHMODAT}, {call: unix.SYS_FCHMODAT2},
	{call: unix.SYS_SETXATTR}, {call: unix.SYS_LSETXATTR}, {call: unix.SYS_FSETXATTR}, {call: unix.SYS_SETXATTRAT}, // access lists
	{call: unix.SYS_IOPRIO_SET},
	{unix.SYS_PRLIMIT64, []uint32{0}},
	{unix.SYS_SCHED_SETAFFINITY, []uint32{0}},
	{unix.SYS_SCHED_SETATTR, []uint32{0}},
	{unix.SYS_SCHED_SETPARAM, []uint32{0}},
	{unix.SYS_SCHED_SETSCHEDULER, []uint32{0}},
	{unix.SYS_SETPRIORITY, []uint32{0, 1}}, // nice uses it
}

// filter is the program for seccomp that refuses them.
var filter = func() []unix.SockFilter {
	const no = unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM)
	load := func(at uint32) unix.SockFilter {
		return unix.SockFilter{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: at}
	}
	give := func(what uint32) unix.SockFilter {
		return unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: what}
	}
	// unlessEqual skips so many lines when the loaded value is another one.
	unlessEqual := func(value uint32, skip int) unix.SockFilter {
		return unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, Jf: uint8(skip), K: value}
	}
	const number, architecture, arguments = 0, 4, 16 // of struct seccomp_data
	program := []unix.SockFilter{
		load(architecture), {Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, Jt: 1, K: unix.AUDIT_ARCH_X86_64}, give(unix.SECCOMP_RET_KILL_PROCESS),
		load(number), {Code: unix.BPF_JMP | unix.BPF_JGE | unix.BPF_K, Jf: 1, K: 1 << 30}, give(no), // x32, with other numbers
	}
	for _, r := range refused {
		var body []unix.SockFilter
		for _, argument := range r.unless {
			body = append(body, load(arguments+8*argument), unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, Jt: 1, K: 0}, give(no))
		}
		if r.unless == nil {
			body = append(body, give(no))
		} else {
			body = append(body, give(unix.SECCOMP_RET_ALLOW))
		}
		program = append(append(program, unlessEqual(r.call, len(body))), body...)
	}
	return append(program, give(unix.SECCOMP_RET_ALLOW))
}()
