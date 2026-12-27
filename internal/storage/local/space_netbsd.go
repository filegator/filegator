//go:build netbsd

package local

import "errors"

// freeSpaceReported is false because Go's standard syscall package on NetBSD
// has no Statfs wrapper or usable Statfs_t; reading free space would need a
// raw statvfs call or the large x/sys/unix dependency.
const freeSpaceReported = false

// errFreeSpaceUnsupported is returned on NetBSD. The write guard treats a
// failed probe as "no guard" and the admin UI reports free space as
// unavailable, rather than showing an invented number.
var errFreeSpaceUnsupported = errors.New("storage: free space is not supported on NetBSD")

// FreeSpace reports that the platform cannot read free space. Writes still
// fail normally when the OS filesystem fills up.
func (r *Root) FreeSpace() (free, total uint64, err error) {
	return 0, 0, errFreeSpaceUnsupported
}
