//go:build unix && !linux

package proc

import "syscall"

// getsid is the session of the process pid.
func getsid(pid int) (int, error) { return syscall.Getsid(pid) }
