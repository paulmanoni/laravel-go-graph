package graph

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/paulmanoni/laravel-go-graph/graphql"
	"go.laravel.com/validation"
	"go.laravel.com/web"
)

// Error is an error a client may see: its message is shown as it is and its
// code goes in the response's extensions.code.
//
//	return nil, graph.NewError("ALREADY_APPLIED", "You have already applied for this job.")
type Error struct {
	Code    string
	Message string
	// Extensions are added to the error's extensions beside its code.
	Extensions map[string]any
}

// NewError is a client-facing error with code and message.
func NewError(code, message string) *Error { return &Error{Code: code, Message: message} }

func (e *Error) Error() string { return e.Message }

// The errors the access checks return. Return them from a resolver too.
var (
	ErrUnauthenticated = NewError("UNAUTHENTICATED", "Unauthenticated.")
	ErrForbidden       = NewError("FORBIDDEN", "This action is unauthorized.")
	ErrNotFound        = NewError("NOT_FOUND", "Not found.")
	ErrUnavailable     = NewError("UNAVAILABLE", "This operation is unavailable.")
)

// Invalid reports validation errors, as validation.Validate returns them:
// the message is the first error and extensions.validation holds them all,
// by field.
//
//	if invalid, err := validation.Validate(ctx, &args); err != nil || len(invalid) > 0 {
//		return nil, cmp.Or(err, graph.Invalid(invalid))
//	}
func Invalid(errs validation.Errors) error {
	fields := map[string][]string{}
	message := "The given data was invalid."
	for name, messages := range errs.All() {
		fields[name] = messages
		if len(fields) == 1 && len(messages) > 0 {
			message = messages[0]
		}
	}
	return &Error{Code: "VALIDATION", Message: message, Extensions: map[string]any{"validation": fields}}
}

// present turns a field's error into the response's: a *Error, a
// *web.Error under 500 and a missing row are shown; any other error is
// logged and shown as an internal error unless debug is on.
func present(debug bool) func(context.Context, error) []*graphql.Error {
	return func(ctx context.Context, err error) []*graphql.Error {
		if e, ok := errors.AsType[*Error](err); ok {
			ext := map[string]any{"code": e.Code}
			for k, v := range e.Extensions {
				ext[k] = v
			}
			return []*graphql.Error{{Message: e.Message, Extensions: ext, Err: err}}
		}
		if e, ok := errors.AsType[*web.Error](err); ok && e.Status < 500 {
			return []*graphql.Error{{Message: e.Error(), Extensions: map[string]any{"code": statusCode(e.Status)}, Err: err}}
		}
		if errors.Is(err, sql.ErrNoRows) {
			return []*graphql.Error{{Message: ErrNotFound.Message, Extensions: map[string]any{"code": ErrNotFound.Code}, Err: err}}
		}
		slog.ErrorContext(ctx, "graphql resolver failed", "error", err)
		message := "Internal server error."
		if debug {
			message = err.Error()
		}
		return []*graphql.Error{{Message: message, Extensions: map[string]any{"code": "INTERNAL"}, Err: err}}
	}
}

func statusCode(status int) string {
	switch status {
	case http.StatusUnauthorized:
		return ErrUnauthenticated.Code
	case http.StatusUnprocessableEntity:
		return "VALIDATION"
	}
	return strings.ToUpper(strings.ReplaceAll(http.StatusText(status), " ", "_"))
}
