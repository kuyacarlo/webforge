//go:build !linux

package agent

import (
	"io/fs"
	"time"
)

// atime falls back to mtime off Linux; the agent only ships for Linux.
func atime(info fs.FileInfo) time.Time { return info.ModTime().UTC() }
