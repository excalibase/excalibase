package service

import "errors"

// detailOf is what the log and the staff read of a refusal: its cause when it carries one, else its own words.
func detailOf(err error) string {
	var detailed interface{ Detail() string }
	if errors.As(err, &detailed) {
		return detailed.Detail()
	}
	return err.Error()
}
