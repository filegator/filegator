package app

import (
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
)

// systemdListenFDsStart is the first file descriptor systemd passes to a
// socket-activated service (SD_LISTEN_FDS_START).
const systemdListenFDsStart = 3

// systemdListener reads the socket activation environment and turns the single
// inherited descriptor into a net.Listener. It reports active=false when the
// process was not started by systemd, so the normal -addr listener is used.
func systemdListener() (net.Listener, bool, error) {
	count, active, err := systemdFDCount(os.Getenv("LISTEN_PID"), os.Getenv("LISTEN_FDS"), os.Getpid())
	if err != nil || !active {
		return nil, active, err
	}
	names := strings.Split(os.Getenv("LISTEN_FDNAMES"), ":")
	// The variables are consumed by this process; a child must not think it
	// inherited the same socket.
	_ = os.Unsetenv("LISTEN_PID")
	_ = os.Unsetenv("LISTEN_FDS")
	_ = os.Unsetenv("LISTEN_FDNAMES")

	if count != 1 {
		return nil, true, fmt.Errorf("systemd passed %d sockets; FileGator requires exactly one ListenStream socket", count)
	}
	name := "systemd-socket"
	if len(names) > 0 && names[0] != "" {
		name = names[0]
	}
	file := os.NewFile(uintptr(systemdListenFDsStart), name)
	if file == nil {
		return nil, true, fmt.Errorf("systemd socket (%s): invalid file descriptor", name)
	}
	ln, err := net.FileListener(file)
	// FileListener duplicates the descriptor; the inherited file can be
	// closed, while the listener owns the duplicate.
	file.Close()
	if err != nil {
		return nil, true, fmt.Errorf("systemd socket (%s): %w", name, err)
	}
	return ln, true, nil
}

// systemdFDCount validates LISTEN_PID and LISTEN_FDS against this process.
func systemdFDCount(pidEnv, fdsEnv string, pid int) (int, bool, error) {
	if pidEnv == "" || fdsEnv == "" {
		return 0, false, nil
	}
	listenPID, err := strconv.Atoi(pidEnv)
	if err != nil || listenPID != pid {
		return 0, false, nil
	}
	count, err := strconv.Atoi(fdsEnv)
	if err != nil || count < 0 {
		return 0, true, fmt.Errorf("invalid LISTEN_FDS %q", fdsEnv)
	}
	if count == 0 {
		return 0, false, nil
	}
	if count > 1024 {
		return 0, true, fmt.Errorf("LISTEN_FDS is unreasonably large: %d", count)
	}
	return count, true, nil
}
