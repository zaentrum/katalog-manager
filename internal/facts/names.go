package facts

// Names are the facts this service sends, by the name of each one's topic, in
// the order it declares them.
func Names() []string {
	names := make([]string, len(topics))
	for i, t := range topics {
		names[i] = t.name
	}
	return names
}
