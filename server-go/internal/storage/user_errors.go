package storage

import "errors"

// ErrUserExists refuses an account whose username or email another account already has.
var ErrUserExists = errors.New("username or email already in use")
