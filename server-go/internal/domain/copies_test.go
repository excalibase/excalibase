package domain

import "testing"

func TestValidCopiesByEngine(t *testing.T) {
	cases := []struct {
		engine DatabaseType
		copies int
		want   bool
	}{
		{PostgreSQL, 0, false}, {PostgreSQL, 1, true}, {PostgreSQL, 2, true}, {PostgreSQL, 3, true}, {PostgreSQL, 4, false},
		{MySQL, 1, true}, {MySQL, 2, false}, {MySQL, 3, true}, {MySQL, 5, false}, {MySQL, -1, false},
	}
	for _, c := range cases {
		if got := ValidCopies(c.engine, c.copies); got != c.want {
			t.Errorf("%s %d copies: got %v, want %v", c.engine, c.copies, got, c.want)
		}
	}
}
