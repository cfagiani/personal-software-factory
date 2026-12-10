// Package v1 holds the typed, versioned request and result definitions
// shared by the factory MCP server, its host adapters and its tests.
//
// Every tool input and output in this package is part of the published
// contract; changes require a new version directory.
package v1

import (
	"encoding/json"
	"errors"
	"fmt"
)

// ErrorCode classifies the structured errors returned by factory tools.
type ErrorCode string

const (
	// CodeInvalidRequest marks malformed, missing or unusable input.
	CodeInvalidRequest ErrorCode = "INVALID_REQUEST"
	// CodeNotFound marks a request that matched no record.
	CodeNotFound ErrorCode = "NOT_FOUND"
	// CodeConflict marks a reused idempotency key carrying different content.
	CodeConflict ErrorCode = "CONFLICT"
	// CodeInternal marks an unexpected failure inside the server.
	CodeInternal ErrorCode = "INTERNAL"
	// CodeCatalogError marks invalid, missing or contradictory catalog documents.
	CodeCatalogError ErrorCode = "CATALOG_ERROR"
	// CodeStaleSpec marks work pinned to a spec revision that is no longer current.
	CodeStaleSpec ErrorCode = "STALE_SPEC"
	// CodeStaleClaim marks a claim whose lease or generation is no longer valid.
	CodeStaleClaim ErrorCode = "STALE_CLAIM"
	// CodeImpactReviewRequired marks new canonical changes that require impact review.
	CodeImpactReviewRequired ErrorCode = "IMPACT_REVIEW_REQUIRED"
	// CodeBlockedByRun marks a feature or worktree owned by another active run.
	CodeBlockedByRun ErrorCode = "BLOCKED_BY_RUN"
	// CodeCanonicalRefUnavailable marks a canonical ref that cannot be read or fetched.
	CodeCanonicalRefUnavailable ErrorCode = "CANONICAL_REF_UNAVAILABLE"
	// CodePublicationPending marks an accepted change awaiting confirmation on the canonical branch.
	CodePublicationPending ErrorCode = "PUBLICATION_PENDING"
)

// Error is the structured domain error carried by factory tool results.
type Error struct {
	Code    ErrorCode      `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
}

// Error implements the error interface.
func (e *Error) Error() string {
	if e == nil {
		return "<nil factory error>"
	}
	if len(e.Details) == 0 {
		return fmt.Sprintf("%s: %s", e.Code, e.Message)
	}
	details, err := json.Marshal(e.Details)
	if err != nil {
		return fmt.Sprintf("%s: %s", e.Code, e.Message)
	}
	return fmt.Sprintf("%s: %s (%s)", e.Code, e.Message, details)
}

// NewError builds an *Error with the given code and a formatted message.
func NewError(code ErrorCode, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// WithDetails attaches structured details to the error and returns it.
func (e *Error) WithDetails(details map[string]any) *Error {
	if e.Details == nil {
		e.Details = make(map[string]any, len(details))
	}
	for k, v := range details {
		e.Details[k] = v
	}
	return e
}

// AsError converts any error into a *Error, wrapping unexpected failures
// as CodeInternal so tools always answer with a classified error.
func AsError(err error) *Error {
	if err == nil {
		return nil
	}
	var domain *Error
	if errors.As(err, &domain) {
		return domain
	}
	return NewError(CodeInternal, "%s", err.Error())
}
