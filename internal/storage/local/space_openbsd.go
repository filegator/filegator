//go:build openbsd

package local

import "syscall"

const freeSpaceReported = true

// FreeSpace reports the bytes available to unprivileged writers and the total
// size of the filesystem holding the root. F_bavail is used rather than F_bfree
// so the reserve the operating system keeps for root is not counted as usable.
// OpenBSD statfs fields carry the F_ prefix (syscall.Statfs_t).
func (r *Root) FreeSpace() (free, total uint64, err error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(r.dir, &stat); err != nil {
		return 0, 0, err
	}
	blockSize := uint64(stat.F_bsize)
	return uint64(stat.F_bavail) * blockSize, uint64(stat.F_blocks) * blockSize, nil
}
