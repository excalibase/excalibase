package fixtures

import (
	"context"
	"database/sql"
	"fmt"
	str "strings"
	"strings"
)

type holder struct {
	ctx context.Context
}

func (h holder) name() string { return "holder-name" }

func eight(a, b, c, d, e, f, g, h int) int { return a + b + c + d + e + f + g + h }

func shadow(cap int) int { return cap }

func ungrouped(a int, b int) int { return a + b }

func repeat() []string { return []string{"repeated-value", "repeated-value", "repeated-value"} }

func empty(ok bool) {
	if ok {
	}
}

func query(db *sql.DB, table string) error {
	statement := fmt.Sprintf("SELECT * FROM %s WHERE id = %d", table, 1)
	_, err := db.Query(statement)
	if err != nil {
		return err
	}
	_, err = db.Query("SELECT * FROM " + table)
	return err
}

func tangled(xs []int, x int) int {
	n := 0
	for _, i := range xs {
		if i > x {
			for _, j := range xs {
				if j > i {
					if j%2 == 0 && i%3 == 0 || j == x {
						n++
					} else if j == 3 {
						n--
					}
				}
			}
		}
	}
	return n + len(str.ToUpper("a")) + len(strings.ToLower("b"))
}
