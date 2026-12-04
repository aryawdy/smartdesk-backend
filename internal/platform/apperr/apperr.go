// Package apperr defines errors that carry an HTTP status and a stable
// machine-readable code, so handlers can translate them uniformly.
package apperr

import (
	"errors"
	"fmt"
	"net/http"
)

type Error struct {
	Status  int
	Code    string
	Message string
}

func (e *Error) Error() string { return fmt.Sprintf("%s: %s", e.Code, e.Message) }

func New(status int, code, message string) *Error {
	return &Error{Status: status, Code: code, Message: message}
}

func BadRequest(code, msg string) *Error    { return New(http.StatusBadRequest, code, msg) }
func Unauthorized(msg string) *Error        { return New(http.StatusUnauthorized, "unauthorized", msg) }
func Forbidden(msg string) *Error           { return New(http.StatusForbidden, "forbidden", msg) }
func NotFound(what string) *Error           { return New(http.StatusNotFound, "not_found", what+" not found") }
func Conflict(code, msg string) *Error      { return New(http.StatusConflict, code, msg) }
func Unprocessable(code, msg string) *Error { return New(http.StatusUnprocessableEntity, code, msg) }

// As extracts an *Error from err's chain.
func As(err error) (*Error, bool) {
	var e *Error
	if errors.As(err, &e) {
		return e, true
	}
	return nil, false
}
