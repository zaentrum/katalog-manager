package store

// WaitsFor starts the details of a step that say what its title waits for.
const WaitsFor = "waits_for="

// OnlySaysAWaitSQL is true of the processing step s (a name of the table in
// the query around it) that is a package step made only to say that its title
// waits for a subtitle file. It is made without a time of change, and every
// writer that takes it over sets one.
func OnlySaysAWaitSQL(s string) string {
	return "(" + s + ".step = 'package' AND " + s + ".modifiedat IS NULL AND starts_with(COALESCE(" + s + ".details, ''), '" + WaitsFor + "'))"
}
