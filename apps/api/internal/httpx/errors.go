// Package httpx holds the HTTP conventions every handler shares: the error envelope,
// request correlation, and panic recovery.
package httpx

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/labstack/echo/v4"
)

// Error codes are stable machine-readable identifiers. Clients branch on these; the
// message is for humans and may be reworded without notice.
const (
	CodeBadRequest       = "bad_request"
	CodeInvalidTimeframe = "invalid_timeframe"
	CodeUnauthorized     = "unauthorized"
	CodeForbidden        = "forbidden"
	CodeNotFound         = "not_found"
	CodeConflict         = "conflict"
	CodePayloadTooLarge  = "payload_too_large"
	CodeRateLimited      = "rate_limited"
	CodeUnavailable      = "service_unavailable"
	CodeInternal         = "internal_error"
)

// ErrorBody is the payload of every error response.
//
// Details carries structured context: the offending field on a validation failure, or the
// correlation identifier on an internal failure so a user can quote it. It never carries a
// stack trace, SQL text, or an upstream credential.
type ErrorBody struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
}

// ErrorResponse is the top-level shape, so clients can discriminate on the presence of
// "error" without inspecting the status code.
type ErrorResponse struct {
	Error ErrorBody `json:"error"`
}

// APIError is an error that carries its own HTTP status and envelope.
type APIError struct {
	Status  int
	Code    string
	Message string
	Details map[string]any
	// Cause is logged server-side and never serialized to the client.
	Cause error
}

func (e *APIError) Error() string {
	if e.Cause != nil {
		return e.Code + ": " + e.Message + ": " + e.Cause.Error()
	}
	return e.Code + ": " + e.Message
}

func (e *APIError) Unwrap() error { return e.Cause }

// NewError builds an APIError.
func NewError(status int, code, message string) *APIError {
	return &APIError{Status: status, Code: code, Message: message}
}

// WithDetail attaches one structured detail field.
func (e *APIError) WithDetail(key string, value any) *APIError {
	if e.Details == nil {
		e.Details = map[string]any{}
	}
	e.Details[key] = value
	return e
}

// WithCause attaches the underlying error for server-side logging only.
func (e *APIError) WithCause(err error) *APIError {
	e.Cause = err
	return e
}

// Common constructors, kept so handlers do not re-invent status/code pairings.

func BadRequest(message string) *APIError {
	return NewError(http.StatusBadRequest, CodeBadRequest, message)
}

func Unauthorized(message string) *APIError {
	return NewError(http.StatusUnauthorized, CodeUnauthorized, message)
}

// NotFound is also the correct response for a resource owned by another account: telling
// an unauthorised caller that something exists is itself a disclosure.
func NotFound(message string) *APIError {
	return NewError(http.StatusNotFound, CodeNotFound, message)
}

func PayloadTooLarge(message string) *APIError {
	return NewError(http.StatusRequestEntityTooLarge, CodePayloadTooLarge, message)
}

func RateLimited(message string) *APIError {
	return NewError(http.StatusTooManyRequests, CodeRateLimited, message)
}

func Internal(cause error) *APIError {
	return NewError(http.StatusInternalServerError, CodeInternal,
		"an unexpected error occurred").WithCause(cause)
}

// ErrorHandler renders every error through the envelope and logs what the client is not
// told.
//
// The split matters: the client gets a stable code and a generic message, while the full
// cause goes to the logs under the request's correlation identifier. The identifier is
// returned in details so a user reporting a failure can quote something that finds the
// server-side line.
func ErrorHandler(err error, c echo.Context) {
	if c.Response().Committed {
		return
	}

	requestID := RequestIDFromContext(c.Request().Context())
	logger := LoggerFrom(c)

	if ClientGone(c, err) {
		logger.Debug("request abandoned by the client", "error", err.Error())
		c.Response().WriteHeader(StatusClientClosedRequest)
		return
	}

	var apiErr *APIError
	var echoErr *echo.HTTPError

	switch {
	case errors.As(err, &apiErr):
		// Nothing to translate.
	case errors.As(err, &echoErr):
		apiErr = fromEcho(echoErr)
	default:
		apiErr = Internal(err)
	}

	if apiErr.Status >= http.StatusInternalServerError {
		// Unhandled: a human needs to look at this.
		logger.Error("request failed",
			"code", apiErr.Code,
			"status", apiErr.Status,
			"error", apiErr.Error(),
		)
	} else {
		logger.Debug("request rejected",
			"code", apiErr.Code,
			"status", apiErr.Status,
			"error", apiErr.Error(),
		)
	}

	if c.Request().Method == http.MethodHead {
		_ = c.NoContent(apiErr.Status)
		return
	}
	if err := c.JSON(apiErr.Status, EnvelopeFor(apiErr, requestID)); err != nil {
		logger.Error("failed to write error response", "error", err.Error())
	}
}

// EnvelopeFor builds the response body for an error.
//
// The correlation identifier is attached only to server-side failures: on a `4xx` the
// caller already knows what they did wrong, and the identifier exists so a user reporting
// something unexplained can quote a value that finds the server-side line.
func EnvelopeFor(apiErr *APIError, requestID string) ErrorResponse {
	details := apiErr.Details
	if apiErr.Status >= http.StatusInternalServerError && requestID != "" {
		if details == nil {
			details = map[string]any{}
		}
		details["request_id"] = requestID
	}

	return ErrorResponse{Error: ErrorBody{
		Code:    apiErr.Code,
		Message: apiErr.Message,
		Details: details,
	}}
}

// WriteError renders an error through the envelope onto a plain http.ResponseWriter.
//
// Needed where a response is produced outside Echo's handler chain — a wrapped
// net/http middleware that rejects a request before any Echo handler runs. Without it those
// paths answer with a bare status code and an empty body, which is a second response shape
// for a client to have to handle.
func WriteError(w http.ResponseWriter, apiErr *APIError, requestID string) {
	w.Header().Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	w.WriteHeader(apiErr.Status)
	_ = json.NewEncoder(w).Encode(EnvelopeFor(apiErr, requestID))
}

// fromEcho maps Echo's own errors — chiefly routing 404s and 405s — into the envelope so
// that no response escapes with a different shape.
func fromEcho(e *echo.HTTPError) *APIError {
	code := CodeInternal
	switch e.Code {
	case http.StatusBadRequest:
		code = CodeBadRequest
	case http.StatusUnauthorized:
		code = CodeUnauthorized
	case http.StatusForbidden:
		code = CodeForbidden
	case http.StatusNotFound, http.StatusMethodNotAllowed:
		code = CodeNotFound
	case http.StatusConflict:
		code = CodeConflict
	case http.StatusRequestEntityTooLarge:
		code = CodePayloadTooLarge
	case http.StatusTooManyRequests:
		code = CodeRateLimited
	case http.StatusServiceUnavailable:
		code = CodeUnavailable
	}

	message := http.StatusText(e.Code)
	// Echo's default messages are safe strings like "Not Found"; anything richer may carry
	// internals, so it is logged rather than returned.
	if s, ok := e.Message.(string); ok && s != "" && e.Code < http.StatusInternalServerError {
		message = s
	}

	return &APIError{Status: e.Code, Code: code, Message: message, Cause: e.Internal}
}
