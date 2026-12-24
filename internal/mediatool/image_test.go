package mediatool

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// release is the ffmpeg release the transcoder's and chino-stream's images pin.
const release = "n7.1.5-12-g1fdbca85aa"

// L.C16: katalog-manager's image carries ffmpeg, the release the transcoder's
// and chino-stream's images pin, and it runs there: it says its release, and
// has what joining a package into a Matroska file takes. KATALOG_TEST_IMAGE
// names a built image (the workflow's job image builds one).
func TestL_C16_TheImageCarriesTheMediaTool(t *testing.T) {
	image := os.Getenv("KATALOG_TEST_IMAGE")
	if image == "" {
		t.Skip("KATALOG_TEST_IMAGE names no built image")
	}
	run := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("docker", append([]string{"run", "--rm", "--network", "none", "--entrypoint", Name,
			image, "-hide_banner"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("%s %v in %s: %v\n%s", Name, args, image, err, out)
		}
		return string(out)
	}
	if out := run("-version"); !strings.HasPrefix(out, "ffmpeg version "+release) {
		t.Errorf("the image's ffmpeg is not the release %s:\n%s", release, out)
	}
	if out := run("-h", "muxer=matroska"); !strings.Contains(out, "Muxer matroska") {
		t.Errorf("the image's ffmpeg writes no Matroska:\n%s", out)
	}
	if out := run("-h", "demuxer=mov"); !strings.Contains(out, "Demuxer mov") {
		t.Errorf("the image's ffmpeg reads no MP4:\n%s", out)
	}
}
