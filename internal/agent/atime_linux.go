package agent

import (
	"io/fs"
	"syscall"
	"time"
)

// atime returns a file's access time (Linux stat).
func atime(info fs.FileInfo) time.Time {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return time.Unix(st.Atim.Sec, st.Atim.Nsec).UTC()
	}
	return info.ModTime()
}
