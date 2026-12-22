package folderwatch

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// More reports at once than the kernel keeps: it says so, and nobody believes
// that nothing happened.
func TestLC8ReportsTheKernelLosesAreToldLost(t *testing.T) {
	dir := t.TempDir()
	w := open(t, []string{dir}, nil)
	w.mu.Lock() // the first report waits here, and the kernel's queue fills up
	for i := range 40000 {
		if err := os.WriteFile(dir+"/"+strconv.Itoa(i)+".mkv", nil, 0o644); err != nil {
			t.Error(err)
			break
		}
	}
	w.mu.Unlock()
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if w.Lost() {
			return
		}
		if time.Now().After(end) {
			t.Fatal("the reports lost are not told")
		}
	}
}

// The system has no watcher left to give.
func TestLC8NoWatcherLeftIsALimitReached(t *testing.T) {
	var was syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &was); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	open, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	// Room for the folder that is read, and none for the watcher's three.
	low := was
	low.Cur = uint64(len(open)) + 1
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &low); err != nil {
		t.Fatal(err)
	}
	_, err = Open(context.Background(), []string{dir}, nil, videos)
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &was); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(err, ErrTooMany) {
		t.Errorf("%v", err)
	}
}

// A network share is found out, also as a folder below one that is watched, and
// though what this machine writes into it is reported.
func TestLC8ANetworkShareIsNotBelieved(t *testing.T) {
	_, share := storetest.NetworkShare(t)
	if _, err := Open(context.Background(), []string{share}, nil, videos); !errors.Is(err, ErrSilent) {
		t.Errorf("the share: %v", err)
	}
	dir := t.TempDir()
	mount(t, dir+"/films", "--bind", share)
	if _, err := Open(context.Background(), []string{dir}, nil, videos); !errors.Is(err, ErrSilent) {
		t.Errorf("a share below: %v", err)
	}
}

// A share that is mounted below a folder that is watched, and a disk: the first
// is told as one that can't be watched any longer, both as other folders.
func TestLC8AMountBelowAWatchedFolderIsTold(t *testing.T) {
	storetest.NetworkShare(t) // where one is, mounting is allowed
	dir := t.TempDir()
	w := open(t, []string{dir}, nil)
	mount(t, dir+"/films", "-t", "tmpfs", "tmpfs")
	if w.Same() {
		t.Error("a disk mounted below is not told")
	}
}

func mount(t *testing.T, at string, args ...string) {
	t.Helper()
	if err := os.MkdirAll(at, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("sudo", append(append([]string{"-n", "mount"}, args...), at)...).CombinedOutput(); err != nil {
		t.Fatalf("mount %v: %v: %s", args, err, out)
	}
	t.Cleanup(func() {
		if out, err := exec.Command("sudo", "-n", "umount", "-l", at).CombinedOutput(); err != nil {
			t.Errorf("umount %s: %v: %s", at, err, out)
		}
	})
}
