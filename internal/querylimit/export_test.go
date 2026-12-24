package querylimit

// Extent is a document's selections, its fragments spread, and its depth, as
// the handler counts them.
func Extent(query string) (selections, depth int) {
	d, err := parse(query)
	if err != nil {
		return -1, -1
	}
	e := d.measure(1 << 30)
	return e.selections, e.depth
}
