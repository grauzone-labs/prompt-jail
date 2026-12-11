//go:build unix

package main

import "syscall"

// Keep open from waiting on a pipe or following a symlink introduced
// after the path check. Nonblocking I/O does not affect a regular file.
const auditEventOpenFlags = syscall.O_NONBLOCK | syscall.O_NOFOLLOW
