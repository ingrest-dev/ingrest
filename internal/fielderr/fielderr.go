package fielderr

import "fmt"

type Error struct {
	Field string
	Msg   string
	Err   error
}

func (e *Error) Error() string { return e.Field + ": " + e.Msg }

func (e *Error) Unwrap() error { return e.Err }

func New(kind error, field, format string, args ...any) error {
	return &Error{Field: field, Msg: fmt.Sprintf(format, args...), Err: kind}
}
