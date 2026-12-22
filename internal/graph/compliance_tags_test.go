package graph

import (
	"slices"
	"testing"
)

// K.C29: the rules a title breaks read as the view rules names them, each
// once, in the view's order; one with no name yet reads as its own, last.
func TestTheRulesATitleBreaksReadAsTheViewNamesThem_K_C29(t *testing.T) {
	var findings []ComplianceFinding
	for _, rule := range []string{"SOMETHING_NEW", "IMAGE_SUBTITLES_MISSING", "NO_SURROUND", "VIDEO_NOT_HEVC", "OVER_SIZE_CAP",
		"OVER_BITRATE_CAP", "PACKAGING_FAILED", "NOT_PACKAGED", "NO_SURROUND"} {
		findings = append(findings, ComplianceFinding{Rule: rule})
	}
	got := (&complianceRowResolver{m: ComplianceRow{Findings: findings}}).RuleTags()
	want := []string{"not packaged", "packaging failed", "bit rate > cap", "size > cap", "not HEVC", "no surround",
		"image subs missing", "something new"}
	if !slices.Equal(got, want) {
		t.Errorf("tags %q, want %q", got, want)
	}
	if none := (&complianceRowResolver{}).RuleTags(); none == nil || len(none) != 0 {
		t.Errorf("a title without findings: %#v, want an empty list", none)
	}
}
