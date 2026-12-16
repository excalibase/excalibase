package service

import "strings"

// passwordStatements counts the statements on stdin that set a password; ending the old sessions is not one.
func passwordStatements(stdin []string) int {
	count := 0
	for _, statement := range stdin {
		if strings.Contains(statement, "PASSWORD") {
			count++
		}
	}
	return count
}
