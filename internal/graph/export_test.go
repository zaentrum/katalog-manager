package graph

// The callers and the configuration of this package's tests, for those outside
// it, which may wire the scanner in: it is built on this package.
var (
	TestConfig = testConfig
	Viewer     = viewer
	Admin      = admin
	Service    = service
	Addon      = addon
	As         = as
	// WithItemView gives a test schema the view item reads.
	WithItemView = withItemView
)
