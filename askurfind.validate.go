// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

import "github.com/go-playground/validator/v10"

// structValidator is the single shared validator instance (safe for concurrent
// reuse) used for both config and memo front-matter validation.
var structValidator = validator.New(validator.WithRequiredStructEnabled())

// memoValidator aliases the shared instance for readability at memo call sites.
var memoValidator = structValidator

// firstValidationField returns the struct field of the first validation failure,
// or an empty string if the error is not a validator.ValidationErrors.
func firstValidationField(err error) string {
	var verrs validator.ValidationErrors
	if ok := asValidationErrors(err, &verrs); ok && len(verrs) > 0 {
		return verrs[0].Field()
	}
	return ""
}

// asValidationErrors is a tiny errors.As shim kept local to avoid importing
// errors just for one call.
func asValidationErrors(err error, target *validator.ValidationErrors) bool {
	if v, ok := err.(validator.ValidationErrors); ok {
		*target = v
		return true
	}
	return false
}
