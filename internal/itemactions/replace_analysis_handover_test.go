package itemactions

import (
	"slices"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/events"
	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// A transcode that is finished and not packaged left its encode for the
// packager, which would package it as the new file's: a replace with another
// file has both wait afresh, whether or not it was asked to encode. A package
// that runs is left to end.
func TestAnEncodeOfTheOldFileNotYetPackagedIsNotPackaged(t *testing.T) {
	for _, tc := range []struct {
		name, transcode, pkg string
		again                bool
	}{
		{"the package failed for good", "done", `status = 'failed', failures = 3`, true},
		{"the package waits for the packager", "done", `status = 'pending', modifiedat = localtimestamp`, true},
		{"no encode was needed of the old file", "not_applicable", `status = 'failed', failures = 3`, true},
		{"the package runs", "done", `status = 'in_progress', modifiedat = localtimestamp`, false},
		{"the package is made", "done", `status = 'done'`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, b := analysed(t)
			storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemprocessingsteps SET status = $2
				WHERE item_id = $1 AND step = 'transcode'`, bunny, tc.transcode)
			storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemprocessingsteps SET `+tc.pkg+`
				WHERE item_id = $1 AND step = 'package'`, bunny)
			before := stepsOfItem(t, f.st, bunny)

			res, err := f.svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: f.cur})
			if err != nil || !res.Replaced {
				t.Fatalf("ReplaceSource: %+v, %v", res, err)
			}
			got := stepsOfItem(t, f.st, bunny)
			waits := slices.Contains(got, "transcode pending") && slices.Contains(got, "package pending")
			if waits != tc.again {
				t.Errorf("the steps: %v (before %v), want both waiting: %v", got, before, tc.again)
			}
			if tc.again != (res.Reencode != nil && res.Reencode.Reencoded == 1) {
				t.Errorf("the answer: %+v", res.Reencode)
			}
			if said := strings.Contains(res.Message, "it is not encoded again"); said == tc.again {
				t.Errorf("the message: %s", res.Message)
			}
			// the analyzer tells the transcoder
			if got, want := b.take(), []string{events.TopicEnriched + " " + bunny + " analyze reencode movie"}; !slices.Equal(got, want) {
				t.Errorf("sent %v, want %v", got, want)
			}
		})
	}
}

// A second replace while the first one's file still waits for its transcode
// leaves it waiting, and says so: that run has not begun, and reads the file
// the title has when it does.
func TestASecondReplaceSaysTheNewFileStillWaits(t *testing.T) {
	f, _ := analysed(t)
	if _, err := f.svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: f.cur, Reencode: true}); err != nil {
		t.Fatal(err)
	}
	third := f.write(t, "media/Third.mkv", 7777)

	res, err := f.svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: third, Reencode: true})
	if err != nil || !res.Replaced || res.Reencode == nil || res.Reencode.Busy != 1 {
		t.Fatalf("ReplaceSource: %+v, %v", res, err)
	}
	if !strings.HasPrefix(res.Reencode.Message, "the new file is still waiting: transcode has waited for its worker since ") {
		t.Errorf("the answer: %s", res.Reencode.Message)
	}
	for _, wrong := range []string{"twice", "old file's: encode the title again"} {
		if strings.Contains(res.Message, wrong) {
			t.Errorf("the message says %q: %s", wrong, res.Message)
		}
	}
}
