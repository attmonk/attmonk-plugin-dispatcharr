package config

import "errors"

// Names of the connection fields a validation error can point at. They match
// the JSON keys of the admin connection form, so the browser can attach the
// message to the right input.
const (
	FieldSourceMode = "sourceMode"
	FieldBaseURL    = "baseUrl"
	FieldUsername   = "username"
	FieldPassword   = "password"
	FieldAPIKey     = "apiKey"
	FieldM3UURL     = "m3uUrl"
	FieldEPGXMLURL  = "epgXmlUrl"
)

// FieldError is a validation failure about one connection field. Error()
// returns the same text the plain errors had.
type FieldError struct {
	Field string
	msg   string
}

func (e *FieldError) Error() string { return e.msg }

func fieldError(field, msg string) error { return &FieldError{Field: field, msg: msg} }

// FieldOf returns the field a validation error is about, or "" when err is not
// a FieldError.
func FieldOf(err error) string {
	var fieldErr *FieldError
	if errors.As(err, &fieldErr) && fieldErr != nil {
		return fieldErr.Field
	}
	return ""
}
