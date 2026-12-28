package names

import "strings"

// Within is the path of what lies at path within folder, "" for the folder itself,
// by the rule's own comparison, whole parts; ok is false for what lies elsewhere.
func Within(folder, path string) (rest string, ok bool) {
	if !within(folder, path) {
		return "", false
	}
	return strings.TrimPrefix(strings.TrimPrefix(path, strings.TrimSuffix(folder, "/")), "/"), true
}
