package auth

import "errors"

// Errors returned by a UserStore.
var (
	ErrEmailTaken   = errors.New("auth: email already taken")
	ErrUserNotFound = errors.New("auth: user not found")
)
