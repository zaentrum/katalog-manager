package folderwatch

import (
	"os"
	"strings"
	"syscall"
)

// reporting are the file systems, by their number in statfs, that report every
// change of a file: those whose changes all go through this machine's kernel.
// One that is not here reports nothing, or not everything, and is never believed
// quiet: a network share (NFS 0x6969, SMB 0xfe534d42 and 0xff534d42) says nothing
// of what its server or another machine writes, and of a file system in user
// space (0x65735546), of a virtual machine's (9p, virtiofs) and of a cluster's
// that can't be told.
var reporting = map[uint32]bool{
	0xef53:     true, // ext2, ext3, ext4
	0x58465342: true, // xfs
	0x9123683e: true, // btrfs
	0xf2f52010: true, // f2fs
	0x2fc12fc1: true, // zfs
	0xca451a4e: true, // bcachefs
	0x3153464a: true, // jfs
	0x4d44:     true, // vfat
	0x2011bab0: true, // exfat
	0x7366746e: true, // ntfs3
	0x01021994: true, // tmpfs
	0x794c7630: true, // overlayfs
}

// reports reports whether the file system at dir reports every change of a file.
func reports(dir string) (bool, error) {
	var st syscall.Statfs_t
	for {
		switch err := syscall.Statfs(dir, &st); err {
		case nil:
			return reporting[uint32(st.Type)], nil
		case syscall.EINTR:
		default:
			return false, &os.PathError{Op: "statfs", Path: dir, Err: err}
		}
	}
}

// mounts are the lines of this process's mounts at the folders of roots, above
// them or below: another disk there is other files, and no report says so.
func mounts(roots []string) string {
	all, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return ""
	}
	var out strings.Builder
	for line := range strings.Lines(string(all)) {
		f := strings.Fields(line)
		if len(f) < 5 {
			continue
		}
		at := unescape(f[4])
		for _, root := range roots {
			if within(root, at) || within(at, root) {
				out.WriteString(line)
				break
			}
		}
	}
	return out.String()
}

// unescape reads a path of mountinfo, which writes a space as \040.
var unescape = strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`).Replace
