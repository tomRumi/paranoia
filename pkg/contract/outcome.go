package contract

import "errors"

// A confirmed call that failed is one of three things: it did not happen (any other error), the server answered it with an error, or nobody knows whether it happened.
var (
	ErrOutcomeUnknown = errors.New("the outcome is unknown")
	ErrServerAnswered = errors.New("the server answered with an error")
)

type outcomeError struct {
	words string
	is    error
}

func (e outcomeError) Error() string        { return e.words }
func (e outcomeError) Is(target error) bool { return target == e.is }

// Unknown is a failure after the call may have left: it is never sent again.
func Unknown(words string) error { return outcomeError{words, ErrOutcomeUnknown} }

// Answered is the server's own error answer.
func Answered(words string) error { return outcomeError{words, ErrServerAnswered} }
