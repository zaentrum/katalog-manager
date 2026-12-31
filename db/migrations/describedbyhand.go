package migrations

import _ "embed"

// DescribedByHand is 093_described_by_hand.sql: a movie or a series an admin
// describes by hand.
//
//go:embed 093_described_by_hand.sql
var DescribedByHand string
