// Package mediatool finds the media tool the image carries, ffmpeg (L.C16).
// The service starts without it, as a build run from source may lack it: what
// needs it says so where it is asked (an export from a package is refused with
// EXPORT_UNAVAILABLE).
package mediatool

import "os/exec"

// Name is the media tool as it is looked up on the PATH.
const Name = "ffmpeg"

// Find is the path of ffmpeg on the PATH; false when there is none.
func Find() (string, bool) {
	path, err := exec.LookPath(Name)
	return path, err == nil
}
