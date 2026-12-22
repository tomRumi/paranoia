package launcher

import (
	"fmt"
	"syscall"
)

const tmpfsMagic = 0x01021994 // statfs(2): TMPFS_MAGIC

// isTmpfs says whether dir is on a tmpfs (statfs(2)): what is written there is gone at a reboot and never reaches a disk (swap aside).
func isTmpfs(dir string) error {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return err
	}
	if int64(st.Type) != tmpfsMagic {
		return fmt.Errorf("%s is not a tmpfs (file system type 0x%x)", dir, st.Type)
	}
	return nil
}
