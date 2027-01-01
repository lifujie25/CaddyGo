//go:build unix

package caddygo

import "syscall"

// A file replaced with a FIFO between Lstat and OpenFile must not block a scan.
const trafficLogOpenFlags = syscall.O_RDONLY | syscall.O_NONBLOCK
