package service

import (
	"fmt"
	"net/http"
)

// AppError represents a structured HTTP error mapped to RFC 7807 ProblemDetail.
type AppError struct {
	Status int
	Slug   string
	Title  string
	Detail string
}

func (e *AppError) Error() string {
	return fmt.Sprintf("%d %s: %s", e.Status, e.Title, e.Detail)
}

func Unauthorized(slug, detail string) *AppError {
	return &AppError{Status: http.StatusUnauthorized, Slug: slug, Title: "Unauthorized", Detail: detail}
}

func Forbidden(slug, detail string) *AppError {
	return &AppError{Status: http.StatusForbidden, Slug: slug, Title: "Forbidden", Detail: detail}
}

func NotFound(slug, detail string) *AppError {
	return &AppError{Status: http.StatusNotFound, Slug: slug, Title: "Not Found", Detail: detail}
}

func Conflict(slug, detail string) *AppError {
	return &AppError{Status: http.StatusConflict, Slug: slug, Title: "Conflict", Detail: detail}
}

func ValidationError(detail string) *AppError {
	return &AppError{Status: http.StatusUnprocessableEntity, Slug: "validation-error", Title: "Validation Error", Detail: detail}
}
