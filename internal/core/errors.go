package core

import "errors"

var (
	ErrNotFound          = errors.New("not found")
	ErrUnauthenticated   = errors.New("unauthenticated")
	ErrForbidden         = errors.New("forbidden")
	ErrIllegalTransition = errors.New("illegal state transition")
	ErrQuota             = errors.New("quota exceeded")
)
