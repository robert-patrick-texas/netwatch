package domain

import "fmt"

// InvalidError says what is wrong with a request, in words for its user. Any
// other error of an operation is a failure of the daemon.
type InvalidError struct{ msg string }

func (e InvalidError) Error() string { return e.msg }

// Invalidf makes an InvalidError.
func Invalidf(format string, args ...any) error {
	return InvalidError{fmt.Sprintf(format, args...)}
}
