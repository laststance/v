//go:build darwin

package main

import (
	"bytes"
	"syscall"
	"unsafe"
)

const (
	procInfoCallPIDInfo   = 2    // PROC_INFO_CALL_PIDINFO in <sys/proc_info_private.h>
	procPIDVnodePathInfo  = 9    // PROC_PIDVNODEPATHINFO in <sys/proc_info.h>
	vnodeInfoSize         = 152  // struct vnode_info, which comes before the path
	maxPathLength         = 1024 // MAXPATHLEN
	vnodePathInfoSize     = vnodeInfoSize + maxPathLength
	procVnodePathInfoSize = 2 * vnodePathInfoSize // the current directory, then the root directory
)

// processDirectory returns the current directory of a process, or "" when the system does not tell,
// for example for another user's process.
//
// zsh on macOS reports its directory (OSC 7) only to Terminal.app itself, so v has to ask the system.
// pane.workingDirectory calls it. This is what proc_pidinfo in libproc does, without cgo.
func processDirectory(pid int) string {
	var info [procVnodePathInfoSize]byte
	n, _, errno := syscall.Syscall6(syscall.SYS_PROC_INFO, procInfoCallPIDInfo, uintptr(pid), procPIDVnodePathInfo, 0,
		uintptr(unsafe.Pointer(&info[0])), uintptr(len(info)))
	if errno != 0 || n < vnodePathInfoSize {
		return ""
	}
	path, _, _ := bytes.Cut(info[vnodeInfoSize:vnodePathInfoSize], []byte{0})
	return string(path)
}
