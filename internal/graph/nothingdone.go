package graph

// NothingDone marks a refusal that is given before anything is written, so
// that a call with a key is answered it, and is not taken for one that broke
// off (internal/querylimit, Report). Its words stay err's. An error with a
// code of its own says as much by its code, and is not marked: a mark would
// hide the code.
func NothingDone(err error) error { return nothingDone{err} }

type nothingDone struct{ error }

func (e nothingDone) Unwrap() error     { return e.error }
func (e nothingDone) NothingDone() bool { return true }
