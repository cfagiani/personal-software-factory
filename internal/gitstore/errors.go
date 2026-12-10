package gitstore

import (
	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
)

// newCanonicalError builds the domain error for an unreadable canonical ref.
// Freshness-dependent transitions stay pending while this error is returned.
func newCanonicalError(ref string, details map[string]any) error {
	return v1.NewError(v1.CodeCanonicalRefUnavailable,
		"canonical ref %q cannot be resolved in this clone", ref).WithDetails(details)
}

// CanonicalError builds the same domain error for callers outside the
// package that read the canonical branch.
func CanonicalError(ref string, details map[string]any) error {
	return newCanonicalError(ref, details)
}
