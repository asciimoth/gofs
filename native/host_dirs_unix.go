//go:build unix

package native

import "syscall"

// Don't wait for a FIFO writer or acquire a controlling terminal before
// we can check the type of the opened configuration file.
const userDirsOpenFlags = syscall.O_NONBLOCK | syscall.O_NOCTTY
