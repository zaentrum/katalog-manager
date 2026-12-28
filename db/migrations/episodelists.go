package migrations

import _ "embed"

// EpisodeLists is 084_episode_lists.sql: the episodes each matched series has,
// as the reference database lists them, and when each list was read.
//
//go:embed 084_episode_lists.sql
var EpisodeLists string
