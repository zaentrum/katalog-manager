package folderwatch

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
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
	// Of a few files: more paths than are kept count as lost without the kernel.
	for i := range 40000 {
		if err := os.WriteFile(dir+"/"+strconv.Itoa(i%100)+".mkv", []byte("film"), 0o644); err != nil {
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

// The kernel's own limits, of folders and of watchers, in a user namespace of
// the test's: outside it other tests watch folders too.
func TestLC8TheKernelsLimitsAreReached(t *testing.T) {
	if in := os.Getenv("KATALOG_TEST_LIMITED"); in != "" {
		for i := range 5 {
			if err := os.MkdirAll(in+"/"+strconv.Itoa(i), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := Open(context.Background(), []string{in}, nil, videos); !errors.Is(err, ErrTooMany) {
			t.Errorf("%v", err)
		}
		return
	}
	storetest.NetworkShare(t) // where one is, a user namespace may be made
	for limit, most := range map[string]string{"max_inotify_watches": "3", "max_inotify_instances": "0"} {
		run := exec.Command("sh", "-c",
			`echo "$1" > "/proc/sys/user/$2" && KATALOG_TEST_LIMITED="$3" exec "$0" -test.v -test.run '^TestLC8TheKernelsLimitsAreReached$'`,
			os.Args[0], most, limit, t.TempDir())
		run.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWUSER,
			UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
			GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}}}
		if out, err := run.CombinedOutput(); err != nil || !strings.Contains(string(out), "--- PASS") {
			t.Errorf("%s: %v\n%s", limit, err, out)
		}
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
	_, err := Open(context.Background(), []string{dir}, nil, videos)
	if silent := (*SilentError)(nil); !errors.Is(err, ErrSilent) || !errors.As(err, &silent) || silent.Dir != dir+"/films" {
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
